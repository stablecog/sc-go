package rest

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/requests"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
	"golang.org/x/exp/slices"
)

// Error a generation fails with when its images couldn't be checked. It
// fails (and refunds) instead of showing images nobody checked.
const OUTPUT_MODERATION_ERROR = "output_moderation_failed"

type outputCheck struct {
	key     string
	nsfw    bool
	score   float32
	err     error
	downMs  int64
	moderMs int64
}

// moderateGenerationOutputs checks every image of a succeeded generation with
// the moderation API before anyone sees it. Flagged images are deleted and
// dropped from the message and counted in NSFWCount, so a generation whose
// images were all flagged fails as NSFW, as with the old in-worker checker.
// It logs the generation's safety line and reports whether msg changed.
func (c *RestAPI) moderateGenerationOutputs(msg *requests.CogWebhookMessage) (changed bool) {
	if c.SafetyChecker == nil || c.SafetyChecker.Disable ||
		msg.Status != requests.CogSucceeded ||
		(msg.Input.ProcessType != shared.GENERATE && msg.Input.ProcessType != shared.GENERATE_AND_UPSCALE) ||
		len(msg.Output.Images) == 0 || msg.Input.UserID == nil {
		return false
	}
	// The health-check tester skips the checks, as in CreateGeneration
	roles, err := c.Repo.GetRoles(*msg.Input.UserID)
	if err == nil && slices.Contains(roles, "TESTER") {
		return false
	}

	start := time.Now()
	checks := make([]outputCheck, len(msg.Output.Images))
	var wg sync.WaitGroup
	for i, img := range msg.Output.Images {
		wg.Add(1)
		go func(i int, s3Url string) {
			defer wg.Done()
			key, perr := utils.GetPathFromS3URL(s3Url)
			if perr != nil {
				key = s3Url
			}
			ch := outputCheck{key: key}
			s := time.Now()
			data, err := c.getOutputObject(key)
			ch.downMs = time.Since(s).Milliseconds()
			if err == nil {
				s = time.Now()
				ch.nsfw, ch.score, err = c.SafetyChecker.IsImageNSFWWithRetry(data)
				ch.moderMs = time.Since(s).Milliseconds()
			}
			ch.err = err
			checks[i] = ch
		}(i, img.Image)
	}
	wg.Wait()

	var kept []requests.CogWebhookOutputImage
	var scores []string
	var downMs, moderMs int64
	failed := false
	for i, ch := range checks {
		downMs = max(downMs, ch.downMs)
		moderMs = max(moderMs, ch.moderMs)
		switch {
		case ch.err != nil:
			log.Error("Error moderating output image", "id", msg.Input.ID, "key", ch.key, "err", ch.err)
			failed = true
			scores = append(scores, "err")
		case ch.nsfw:
			scores = append(scores, fmt.Sprintf("%.4f!", ch.score))
		default:
			scores = append(scores, fmt.Sprintf("%.4f", ch.score))
			kept = append(kept, msg.Output.Images[i])
		}
	}

	verdict := "passed"
	if failed {
		// Unchecked images must not be shown: fail the generation (refunded)
		verdict = "error_output_check"
		for _, ch := range checks {
			c.deleteOutputObject(ch.key)
		}
		msg.Status = requests.CogFailed
		msg.Error = OUTPUT_MODERATION_ERROR
		msg.Output.Images = nil
		changed = true
	} else if len(kept) < len(msg.Output.Images) {
		flagged := len(msg.Output.Images) - len(kept)
		verdict = fmt.Sprintf("blocked_output %d/%d", flagged, len(msg.Output.Images))
		for _, ch := range checks {
			if ch.nsfw {
				c.deleteOutputObject(ch.key)
			}
		}
		msg.NSFWCount += int32(flagged)
		msg.Output.Images = kept
		changed = true
	}

	log.Infof("🛡️ Safety | gen=%s verdict=%s model=%s | %s | output_download=%dms output_mod=%dms output_scores=%s output_total=%dms",
		msg.Input.ID, verdict, msg.Input.Model, msg.Input.SafetyTimings,
		downMs, moderMs, strings.Join(scores, ","), time.Since(start).Milliseconds())
	return changed
}

func (c *RestAPI) getOutputObject(key string) ([]byte, error) {
	if c.S3 == nil {
		return nil, fmt.Errorf("no S3 client")
	}
	obj, err := c.S3.GetObject(&s3.GetObjectInput{
		Bucket: aws.String(utils.GetEnv().S3BucketName),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, err
	}
	defer obj.Body.Close()
	return io.ReadAll(obj.Body)
}

func (c *RestAPI) deleteOutputObject(key string) {
	if c.S3 == nil {
		return
	}
	_, err := c.S3.DeleteObject(&s3.DeleteObjectInput{
		Bucket: aws.String(utils.GetEnv().S3BucketName),
		Key:    aws.String(key),
	})
	if err != nil {
		log.Error("Error deleting moderated output", "key", key, "err", err)
	}
}
