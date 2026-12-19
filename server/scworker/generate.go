package scworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/service/s3"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/upscale"
	"github.com/stablecog/sc-go/database/enttypes"
	"github.com/stablecog/sc-go/database/repository"
	"github.com/stablecog/sc-go/log"
	"github.com/stablecog/sc-go/server/clip"
	"github.com/stablecog/sc-go/server/discord"
	"github.com/stablecog/sc-go/server/requests"
	"github.com/stablecog/sc-go/server/responses"
	"github.com/stablecog/sc-go/server/stripe"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
	"golang.org/x/exp/slices"
)

func (w *SCWorker) CreateGeneration(source enttypes.SourceType,
	r *http.Request,
	user *ent.User,
	apiTokenId *uuid.UUID,
	clipSvc *clip.ClipService,
	generateReq requests.CreateGenerationRequest) (*responses.ApiSucceededResponse, *responses.ImageGenerationSettingsResponse, *WorkerError) {
	// Queue priority for MQ
	var queuePriority uint8 = shared.QUEUE_PRIORITY_2

	free := user.ActiveProductID == nil
	if free {
		// Re-evaluate if they have paid credits
		count, err := w.Repo.GetNonFreeCreditSum(user.ID)
		if err != nil {
			log.Error("Error getting paid credit sum for users", "err", err)
			return nil, nil, WorkerInternalServerError()
		}
		free = count <= 0
		if !free {
			queuePriority = shared.QUEUE_PRIORITY_3
		}
	}

	var qMax int
	roles, err := w.Repo.GetRoles(user.ID)
	if err != nil {
		log.Error("Error getting roles for user", "err", err)
		return nil, nil, WorkerInternalServerError()
	}
	isSuperAdmin := slices.Contains(roles, "SUPER_ADMIN")
	if isSuperAdmin {
		qMax = math.MaxInt64
	} else {
		qMax = shared.MAX_QUEUED_ITEMS_FREE
	}

	// The health-check tester account. It must never hit the per-user queue cap:
	// an abandoned health-check attempt keeps its generation alive server-side
	// for up to REQUEST_COG_TIMEOUT, and with a free-tier cap of 1 the next
	// attempt lands in the queue-overflow penalty loop — turning health-check
	// retries into guaranteed timeouts and false UNHEALTHY verdicts.
	isTester := slices.Contains(roles, "TESTER")
	if isTester {
		free = false
		qMax = math.MaxInt64
	}
	if !isSuperAdmin && user.ActiveProductID != nil {
		switch *user.ActiveProductID {
		// Starter
		case stripe.GetProductIDs()[1]:
			qMax = shared.MAX_QUEUED_ITEMS_STARTER
			queuePriority = shared.QUEUE_PRIORITY_5
			// Pro
		case stripe.GetProductIDs()[2]:
			qMax = shared.MAX_QUEUED_ITEMS_PRO
			queuePriority = shared.QUEUE_PRIORITY_5
		// Ultimate
		case stripe.GetProductIDs()[3]:
			qMax = shared.MAX_QUEUED_ITEMS_ULTIMATE
			queuePriority = shared.QUEUE_PRIORITY_5
		default:
			log.Warn("Unknown product ID", "product_id", *user.ActiveProductID)
		}
		// // Get product level
		// for level, product := range GetProductIDs() {
		// 	if product == *user.ActiveProductID {
		// 		prodLevel = level
		// 		break
		// 	}
		// }
	}
	for _, role := range roles {
		switch role {
		case "ULTIMATE":
			free = false
			if qMax < shared.MAX_QUEUED_ITEMS_ULTIMATE {
				qMax = shared.MAX_QUEUED_ITEMS_ULTIMATE
			}
		case "PRO":
			free = false
			if qMax < shared.MAX_QUEUED_ITEMS_PRO {
				qMax = shared.MAX_QUEUED_ITEMS_PRO
			}
		case "STARTER":
			free = false
			if qMax < shared.MAX_QUEUED_ITEMS_STARTER {
				qMax = shared.MAX_QUEUED_ITEMS_STARTER
			}
		}
	}

	if isSuperAdmin {
		queuePriority = shared.QUEUE_PRIORITY_4
	}

	// With gift credits, give them a priority in between super admins and paid credits
	if !free && queuePriority < shared.QUEUE_PRIORITY_5 {
		// Re-evaluate if they have paid credits
		paidCount, err := w.Repo.GetPaidCreditSum(user.ID)
		if err != nil {
			log.Error("Error getting paid credit sum for users", "err", err)
			return nil, nil, WorkerInternalServerError()
		}
		if paidCount > 0 {
			queuePriority = shared.QUEUE_PRIORITY_5
		}
	}

	// Health checks measure worker liveness, not queue depth — don't let test
	// generations starve behind a burst of real traffic.
	if isTester {
		queuePriority = shared.QUEUE_PRIORITY_5
	}

	if user.BannedAt != nil {
		return nil, nil, &WorkerError{http.StatusForbidden, fmt.Errorf("user_banned"), ""}
	}

	// Validation
	if !isSuperAdmin {
		err = generateReq.Validate(source != enttypes.SourceTypeWebUI)
		if err != nil {
			return nil, nil, &WorkerError{http.StatusBadRequest, err, ""}
		}
	} else {
		generateReq.ApplyDefaults()
	}

	// Generations only run at the sizes in shared.GENERATE_SIZES (the worker compiles its
	// models for those); any other request gets the one with the closest aspect ratio.
	if w, h := shared.SnapGenerateSize(*generateReq.Width, *generateReq.Height); w != *generateReq.Width || h != *generateReq.Height {
		log.Info("Snapping generation size", "from", fmt.Sprintf("%dx%d", *generateReq.Width, *generateReq.Height), "to", fmt.Sprintf("%dx%d", w, h))
		generateReq.Width, generateReq.Height = &w, &h
	}

	// Override inference steps always
	defaultInferenceSteps, modelErr := shared.GetCache().GetDefaultInferenceStepsForModel(*generateReq.ModelId)
	if modelErr == nil {
		generateReq.InferenceSteps = &defaultInferenceSteps
	}
	//////////////////////////////////

	// Set settings resp
	initSettings := responses.ImageGenerationSettingsResponse{
		ModelId:        *generateReq.ModelId,
		SchedulerId:    *generateReq.SchedulerId,
		Width:          *generateReq.Width,
		Height:         *generateReq.Height,
		NumOutputs:     *generateReq.NumOutputs,
		GuidanceScale:  *generateReq.GuidanceScale,
		InferenceSteps: *generateReq.InferenceSteps,
		Seed:           generateReq.Seed,
		InitImageURL:   generateReq.InitImageUrl,
		MaskImageURL:   generateReq.MaskImageUrl,
		PromptStrength: generateReq.PromptStrength,
	}

	// Timings of the safety checks, logged on one line (here when blocked,
	// otherwise by the webhook together with the output check)
	safetyTimings := requests.NewSafetyTimings()
	var safetyMu sync.Mutex

	// The URL we send worker
	var signedInitImageUrl string
	// See if init image specified, validate it belongs to user, validate it exists in bucket
	if generateReq.InitImageUrl != "" {
		if utils.IsValidHTTPURL(generateReq.InitImageUrl) {
			// Custom image, do some validation on size, format, etc.
			_, _, err = utils.GetImageWidthHeightFromUrl(generateReq.InitImageUrl, "", shared.MAX_GENERATE_IMAGE_SIZE)
			if err != nil {
				return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("image_url_width_height_error"), ""}
			}
			signedInitImageUrl = generateReq.InitImageUrl
		} else if w.S3Img != nil {
			// Remove s3 prefix
			signedInitImageUrl = strings.TrimPrefix(generateReq.InitImageUrl, "s3://")
			// Hash user ID to see if it belongs to this user
			uidHash := utils.Sha256(user.ID.String())
			if !strings.HasPrefix(signedInitImageUrl, fmt.Sprintf("%s/", uidHash)) {
				return nil, &initSettings, &WorkerError{http.StatusUnauthorized, fmt.Errorf("init_image_not_owned"), ""}
			}
			// Verify exists in bucket
			_, err := w.S3Img.HeadObject(&s3.HeadObjectInput{
				Bucket: aws.String(utils.GetEnv().S3Img2ImgBucketName),
				Key:    aws.String(signedInitImageUrl),
			})
			if err != nil {
				if aerr, ok := err.(awserr.Error); ok {
					switch aerr.Code() {
					case "NotFound": // s3.ErrCodeNoSuchKey does not work, aws is missing this error code so we hardwire a string
						return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("init_image_not_found"), ""}
					default:
						log.Error("Error checking if init image exists in bucket", "err", err)
						return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("unknown_error"), ""}
					}
				}
				return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("init_image_not_found"), ""}
			}
			// Sign object URL to pass to worker
			req, _ := w.S3Img.GetObjectRequest(&s3.GetObjectInput{
				Bucket: aws.String(utils.GetEnv().S3Img2ImgBucketName),
				Key:    aws.String(signedInitImageUrl),
			})
			urlStr, err := req.Presign(24 * time.Hour)
			if err != nil {
				log.Error("Error signing init image URL", "err", err)
				return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("unknown_error"), ""}
			}
			signedInitImageUrl = urlStr
		}

		if signedInitImageUrl == "" {
			return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("invalid_image_url"), ""}
		}

		// Moderate the uploaded image before generating from it
		if !isTester {
			s := time.Now()
			imgBytes, err := w.SafetyChecker.DownloadImageForModeration(signedInitImageUrl)
			var nsfw bool
			var score float32
			if err == nil {
				nsfw, score, err = w.SafetyChecker.IsImageNSFWWithRetry(imgBytes)
			}
			safetyTimings.InitImageMs = time.Since(s).Milliseconds()
			if err != nil {
				log.Error("Error checking init image", "err", err)
				log.Infof("🛡️ Safety | user=%s verdict=error_init_image | %s", user.ID, safetyTimings)
				return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("unknown_error"), ""}
			}
			if nsfw {
				log.Infof("🛡️ Safety | user=%s verdict=blocked_init_image score=%.4f | %s", user.ID, score, safetyTimings)
				return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("nsfw_prompt"), "init_image"}
			}
		}
	}

	// The URL we send worker
	var signedMaskImageUrl string
	// See if init image specified, validate it belongs to user, validate it exists in bucket
	if generateReq.MaskImageUrl != "" {
		if utils.IsValidHTTPURL(generateReq.MaskImageUrl) {
			// Custom image, do some validation on size, format, etc.
			_, _, err = utils.GetImageWidthHeightFromUrl(generateReq.MaskImageUrl, "", shared.MAX_GENERATE_IMAGE_SIZE)
			if err != nil {
				return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("image_url_width_height_error"), ""}
			}
			signedMaskImageUrl = generateReq.MaskImageUrl
		} else if w.S3Img != nil {
			// Remove s3 prefix
			signedMaskImageUrl = strings.TrimPrefix(generateReq.MaskImageUrl, "s3://")
			// Hash user ID to see if it belongs to this user
			uidHash := utils.Sha256(user.ID.String())
			if !strings.HasPrefix(signedMaskImageUrl, fmt.Sprintf("%s/", uidHash)) {
				return nil, &initSettings, &WorkerError{http.StatusUnauthorized, fmt.Errorf("init_image_not_owned"), ""}
			}
			// Verify exists in bucket
			_, err := w.S3Img.HeadObject(&s3.HeadObjectInput{
				Bucket: aws.String(utils.GetEnv().S3Img2ImgBucketName),
				Key:    aws.String(signedMaskImageUrl),
			})
			if err != nil {
				if aerr, ok := err.(awserr.Error); ok {
					switch aerr.Code() {
					case "NotFound": // s3.ErrCodeNoSuchKey does not work, aws is missing this error code so we hardwire a string
						return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("mask_image_not_found"), ""}
					default:
						log.Error("Error checking if mask image exists in bucket", "err", err)
						return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("unknown_error"), ""}
					}
				}
				return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("mask_image_not_found"), ""}
			}
			// Sign object URL to pass to worker
			req, _ := w.S3Img.GetObjectRequest(&s3.GetObjectInput{
				Bucket: aws.String(utils.GetEnv().S3Img2ImgBucketName),
				Key:    aws.String(signedMaskImageUrl),
			})
			urlStr, err := req.Presign(5 * time.Minute)
			if err != nil {
				log.Error("Error signing init image URL", "err", err)
				return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("unknown_error"), ""}
			}
			signedMaskImageUrl = urlStr
		}

		if signedMaskImageUrl == "" {
			return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("invalid_mask_image_url"), ""}
		}
	}

	// Get queue count
	nq, err := w.QueueThrottler.NumQueued(fmt.Sprintf("g:%s", user.ID.String()))
	if err != nil {
		log.Warn("Error getting queue count", "err", err, "user_id", user.ID.String())
	}
	if err == nil && nq > qMax {
		// Get queue overflow size
		overflowSize, err := w.QueueThrottler.NumQueued(fmt.Sprintf("of:%s", user.ID.String()))
		if err != nil {
			log.Warn("Error getting queue overflow count", "err", err, "user_id", user.ID.String())
		}
		// If overflow size is greater than max, return error
		if overflowSize > shared.QUEUE_OVERFLOW_MAX {
			return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("queue_limit_reached"), ""}
		}
		// Overflow size can be 0 so we need to add 1
		overflowSize++
		w.QueueThrottler.IncrementBy(1, fmt.Sprintf("of:%s", user.ID.String()))
		for {
			time.Sleep(time.Duration(shared.QUEUE_OVERFLOW_PENALTY_MS*overflowSize) * time.Millisecond)
			nq, err = w.QueueThrottler.NumQueued(fmt.Sprintf("g:%s", user.ID.String()))
			if err != nil {
				log.Warn("Error getting queue count", "err", err, "user_id", user.ID.String())
			}
			if err == nil && nq <= qMax {
				w.QueueThrottler.DecrementBy(1, fmt.Sprintf("of:%s", user.ID.String()))
				break
			}
			// Update overflow size
			overflowSize, err = w.QueueThrottler.NumQueued(fmt.Sprintf("of:%s", user.ID.String()))
			if err != nil {
				log.Warn("Error getting queue overflow count", "err", err, "user_id", user.ID.String())
			}
			overflowSize++
		}
	}

	// Enforce submit to gallery
	if free {
		generateReq.WasAutoSubmitted = true
		generateReq.SubmitToGallery = true
	}

	// Parse request headers
	var countryCode string
	var thumbmarkID string
	var deviceInfo utils.ClientDeviceInfo
	ipAddress := "system"
	if r != nil {
		thumbmarkID = utils.GetThumbmarkID(r)
		countryCode = utils.GetCountryCode(r)
		deviceInfo = utils.GetClientDeviceInfo(r)
		ipAddress = utils.GetIPAddress(r)
	} else {
		countryCode = "US"
		deviceInfo = utils.ClientDeviceInfo{
			DeviceType:    utils.Bot,
			DeviceOs:      "Linux",
			DeviceBrowser: "Discord",
		}
	}
	// Get model and scheduler name for cog
	model := shared.GetCache().GetGenerationModelFromID(*generateReq.ModelId)
	schedulerName := shared.GetCache().GetSchedulerNameFromID(*generateReq.SchedulerId)
	if model == nil || schedulerName == "" {
		log.Error("Error getting model or scheduler name: %s - %s", *generateReq.ModelId, schedulerName)
		return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("invalid_model_or_scheduler"), ""}
	}

	modelName := model.NameInWorker

	useRunpod := ShouldUseRunpodGenerate(model, w.Redis)
	// The tester account always probes the main SC worker. During a Runpod
	// failover every real generation routes to Runpod, so a tester generation
	// that followed the same flag could never tell whether the main worker
	// recovered (or that it's still down) — the health check would just be
	// measuring Runpod. Forcing the MQ path keeps the probe meaningful.
	if isTester {
		useRunpod = false
	}

	// Format prompts
	generateReq.Prompt = utils.FormatPrompt(generateReq.Prompt)
	generateReq.NegativePrompt = utils.FormatPrompt(generateReq.NegativePrompt)

	// For live page update
	var livePageMsg shared.LivePageMessage
	// For keeping track of this request as it gets sent to the worker
	var requestId uuid.UUID
	var queueId string
	// Cog request
	var cogReqBody requests.CogQueueRequest

	// Credits left after this operation
	var remainingCredits int

	// Create channel to track request
	// Create channel
	activeChl := make(chan requests.CogWebhookMessage)
	// Cleanup
	defer close(activeChl)

	// Wrap everything in a DB transaction
	// We do this since we want our credit deduction to be atomic with the whole process
	if err := w.Repo.WithTx(func(tx *ent.Tx) error {
		// Bind a client to the transaction
		DB := tx.Client()

		// Deduct credits from user
		deducted, err := w.Repo.DeductCreditsFromUser(user.ID, *generateReq.NumOutputs, false, DB)
		if err != nil {
			log.Error("Error deducting credits", "err", err)
			return err
		} else if !deducted {
			return responses.InsufficientCreditsErr
		}

		// The tester account (health checks) uses a fixed, trusted prompt. Skip
		// translation and the NSFW/banned-prompt checks for it: they call external
		// services (translator, moderation API, CLIP), and an outage in any of
		// them would fail the synthetic generation and get misattributed to the
		// worker, triggering a false failover.
		translatedPrompt := generateReq.Prompt
		translatedNegativePrompt := generateReq.NegativePrompt
		if !isTester {
			promptPhaseStart := time.Now()
			translatedPrompt, translatedNegativePrompt, err = w.SafetyChecker.TranslatePrompt(generateReq.Prompt, generateReq.NegativePrompt)
			safetyTimings.TranslateMs = time.Since(promptPhaseStart).Milliseconds()
			if err != nil {
				log.Error("Error translating prompt", "err", err)
				return err
			}
			// Sets the total and logs the line when the request is blocked
			finishTimings := func(verdict string) {
				safetyMu.Lock()
				defer safetyMu.Unlock()
				safetyTimings.PreTotalMs = time.Since(promptPhaseStart).Milliseconds() + max(safetyTimings.InitImageMs, 0)
				if verdict != "" {
					log.Infof("🛡️ Safety | user=%s verdict=%s | %s", user.ID, verdict, safetyTimings)
				}
			}

			nsfwModerationAPIResultChan := make(chan bool, 1)
			bannedPromptResultChan := make(chan bool, 1)
			errChan := make(chan error, 2) // buffered so a check that loses the race never blocks

			// Goroutine to check NSFW
			go func() {
				check, err := w.SafetyChecker.IsPromptNSFW(translatedPrompt, translatedNegativePrompt)
				safetyMu.Lock()
				safetyTimings.PromptModerationMs = check.ModerationMs
				safetyTimings.PromptJudgeMs = check.JudgeMs
				safetyTimings.JudgeTokensIn = check.JudgeTokensIn
				safetyTimings.JudgeTokensOut = check.JudgeTokensOut
				safetyMu.Unlock()
				if err != nil {
					log.Error("Error checking prompt NSFW", "err", err)
					errChan <- err
					return
				}
				if check.NSFW {
					w.Track.GenerationFailedNSFWPrompt(
						user,
						requests.BaseCogRequest{
							Prompt:         generateReq.Prompt,
							NegativePrompt: generateReq.NegativePrompt,
						},
						check.Checker,
						source,
						translatedPrompt,
						"",
						0.0,
						check.Reason,
						check.Score,
						ipAddress,
					)
					errChan <- fmt.Errorf("nsfw: %s|%s", check.Reason, check.Checker)
					return
				}
				nsfwModerationAPIResultChan <- true
			}()

			// Goroutine to check banned embedding
			if clipSvc != nil {
				go func() {
					bannedStart := time.Now()
					defer func() {
						safetyMu.Lock()
						safetyTimings.BannedPromptMs = time.Since(bannedStart).Milliseconds()
						safetyMu.Unlock()
					}()
					embedding, err := clipSvc.GetEmbeddingFromText(translatedPrompt, false)
					if err != nil {
						log.Error("Error fetching embedding", "err", err)
						errChan <- err
						return
					}
					bannedMatches, err := w.Repo.IsBannedPromptEmbedding(embedding, DB)
					if err != nil {
						log.Error("Error checking banned embedding", "err", err)
						// errChan <- err
						bannedPromptResultChan <- true
						return
					}
					if len(bannedMatches) > 0 {
						// Special case for prompts that should also cause a user ban
						isSpecialBanned := false
						hasShouldBanUser := false
						for _, match := range bannedMatches {
							if match.ShouldBanUser {
								hasShouldBanUser = true
								break
							}
						}
						isNewAccount := time.Since(user.CreatedAt) < 24*time.Hour
						if hasShouldBanUser && isNewAccount {
							err := discord.FireBannedUserWebhook(ipAddress, user.Email, user.Email, user.ID.String(), countryCode, thumbmarkID, []string{"New account used special banned prompt."})
							if err == nil {
								_, err = w.Repo.BanUsers([]uuid.UUID{user.ID}, false)
								if err != nil {
									log.Error("Error banning user", "err", err)
								}
								time.Sleep(150 * time.Second)
								isSpecialBanned = true
							}
						}
						w.Track.GenerationFailedNSFWPrompt(
							user,
							requests.BaseCogRequest{
								Prompt: generateReq.Prompt,
							},
							"Banned Prompt Embedding",
							source,
							translatedPrompt,
							bannedMatches[0].ID.String(),
							float64(bannedMatches[0].Similarity),
							"",
							0,
							ipAddress,
						)
						if isSpecialBanned {
							errChan <- fmt.Errorf("error: unknown")
						} else {
							errChan <- fmt.Errorf("nsfw: %s|%s", "sexual_minors", "Banned Prompt Embedding")
						}
						return
					}
					bannedPromptResultChan <- true
				}()
			}

			// Wait for either of the two to complete successfully or fail
			nsfwModerationAPIDone, bannedPromptDone := false, clipSvc == nil // If clipSvc is nil, mark bannedPromptDone as true
			for !(nsfwModerationAPIDone && bannedPromptDone) {
				select {
				case <-nsfwModerationAPIResultChan:
					nsfwModerationAPIDone = true
				case <-bannedPromptResultChan:
					bannedPromptDone = true
				case err := <-errChan:
					if strings.Contains(err.Error(), "nsfw:") {
						finishTimings("blocked_prompt " + strings.TrimSpace(strings.SplitN(err.Error(), "nsfw:", 2)[1]))
					} else {
						finishTimings("error_prompt_check")
					}
					return err
				}
			}
			finishTimings("")
		}

		remainingCredits, err = w.Repo.GetNonExpiredCreditTotalForUser(user.ID, DB)
		if err != nil {
			log.Error("Error getting remaining credits", "err", err)
			return err
		}

		// Create generation
		g, err := w.Repo.CreateGeneration(
			user.ID,
			string(deviceInfo.DeviceType),
			deviceInfo.DeviceOs,
			deviceInfo.DeviceBrowser,
			countryCode,
			generateReq,
			user.ActiveProductID,
			apiTokenId,
			source,
			DB)
		if err != nil {
			log.Error("Error creating generation", "err", err)
			return err
		}

		// Request Id matches generation ID
		requestId = g.ID
		// message_id in amqp
		queueId = utils.Sha256(requestId.String())

		// For live page update
		livePageMsg = shared.LivePageMessage{
			ProcessType:      shared.GENERATE,
			ID:               utils.Sha256(requestId.String()),
			CountryCode:      countryCode,
			Status:           shared.LivePageQueued,
			TargetNumOutputs: *generateReq.NumOutputs,
			Width:            generateReq.Width,
			Height:           generateReq.Height,
			CreatedAt:        g.CreatedAt,
			ProductID:        user.ActiveProductID,
			Source:           source,
		}

		cogReqBody = requests.CogQueueRequest{
			WebhookEventsFilter: []requests.CogEventFilter{requests.CogEventFilterStart, requests.CogEventFilterStart},
			WebhookUrl:          fmt.Sprintf("%s/v1/worker/webhook", utils.GetEnv().PublicApiUrl),
			Input: requests.BaseCogRequest{
				WebhookPrivateUrl:      fmt.Sprintf("%s/v1/worker/webhook", utils.GetEnv().PrivateApiUrl),
				SkipSafetyChecker:      true,
				SkipTranslation:        true,
				WasAutoSubmitted:       generateReq.WasAutoSubmitted,
				APIRequest:             source != enttypes.SourceTypeWebUI,
				ID:                     requestId,
				IP:                     ipAddress,
				ThumbmarkID:            thumbmarkID,
				UserID:                 &user.ID,
				DeviceInfo:             deviceInfo,
				LivePageData:           &livePageMsg,
				Prompt:                 translatedPrompt,
				NegativePrompt:         translatedNegativePrompt,
				OriginalPrompt:         generateReq.Prompt,
				OriginalNegativePrompt: generateReq.NegativePrompt,
				Width:                  generateReq.Width,
				Height:                 generateReq.Height,
				NumInferenceSteps:      generateReq.InferenceSteps,
				GuidanceScale:          generateReq.GuidanceScale,
				Model:                  modelName,
				ModelId:                *generateReq.ModelId,
				Scheduler:              schedulerName,
				SchedulerId:            *generateReq.SchedulerId,
				Seed:                   generateReq.Seed,
				NumOutputs:             generateReq.NumOutputs,
				WebhookToken:           g.WebhookToken,
				OutputImageExtension:   string(shared.DEFAULT_GENERATE_OUTPUT_EXTENSION),
				OutputImageQuality:     utils.ToPtr(shared.DEFAULT_GENERATE_OUTPUT_QUALITY),
				ProcessType:            shared.GENERATE,
				SubmitToGallery:        generateReq.SubmitToGallery,
				InitImageUrl:           signedInitImageUrl,
				MaskImageUrl:           signedMaskImageUrl,
				PromptStrength:         generateReq.PromptStrength,
				RunpodEndpoint:         model.RunpodEndpoint,
			},
		}
		if !isTester {
			safetyMu.Lock()
			timingsCopy := *safetyTimings
			safetyMu.Unlock()
			cogReqBody.Input.SafetyTimings = &timingsCopy
		}

		if generateReq.NumOutputs != nil {
			cogReqBody.Input.SignedUrls = make([]string, *generateReq.NumOutputs)
			for i := 0; i < int(*generateReq.NumOutputs); i++ {
				imgId := fmt.Sprintf("%s.%s", uuid.NewString(), cogReqBody.Input.OutputImageExtension)
				// Sign the URL and append to array
				// If the file does not exist, generate a pre-signed URL
				req, _ := w.S3.PutObjectRequest(&s3.PutObjectInput{
					Bucket: aws.String(utils.GetEnv().S3BucketName),
					Key:    aws.String(imgId),
				})
				urlStr, err := req.Presign(24 * time.Hour) // URL is valid for 15 minutes
				if err != nil {
					log.Errorf("Failed to sign request: %v\n", err)
					return err
				}

				cogReqBody.Input.SignedUrls[i] = urlStr
			}
		}

		if source == enttypes.SourceTypeWebUI {
			cogReqBody.Input.UIId = generateReq.UIId
			cogReqBody.Input.StreamID = generateReq.StreamID
		}

		if cogReqBody.Input.InitImageUrl != "" {
			cogReqBody.Input.InitImageUrlS3 = generateReq.InitImageUrl
		}

		if cogReqBody.Input.MaskImageUrl != "" {
			cogReqBody.Input.MaskImageUrlS3 = generateReq.MaskImageUrl
		}

		_, err = w.Repo.AddToQueueLog(queueId, int(queuePriority), DB)
		if err != nil {
			log.Error("Error adding to queue log", "err", err)
			return err
		}

		if !useRunpod {
			err = w.MQClient.Publish(queueId, cogReqBody, queuePriority)
			if err != nil {
				log.Error("Failed to write request %s to exchange: %v", queueId, err)
				return err
			}
		} else {
			// use QueCon internal queue
			queueName := shared.QueueByPriority(queuePriority)
			// Enqueue task with priority
			opts := []asynq.Option{
				asynq.MaxRetry(3),
				asynq.TaskID(requestId.String()), // Unique Task ID
				asynq.Queue(queueName),           // Queue name
			}

			// Create payload
			rpInput := requests.RunpodInput{
				Input: cogReqBody.Input,
			}
			payload, err := json.Marshal(rpInput)
			if err != nil {
				log.Error("Error marshalling runpod payload", "err", err)
				return err
			}

			_, err = w.AsynqClient.Enqueue(asynq.NewTask(
				shared.ASYNQ_TASK_GENERATE,
				payload,
			), opts...)
			if err != nil {
				log.Error("Failed to enqueue task", "err", err)
				return err
			}
		}

		w.QueueThrottler.IncrementBy(1, fmt.Sprintf("g:%s", user.ID.String()))
		return nil
	}); err != nil {
		log.Error("Error in transaction", "err", err)
		if errors.Is(err, responses.InsufficientCreditsErr) {
			return nil, &initSettings, &WorkerError{http.StatusBadRequest, responses.InsufficientCreditsErr, ""}
		}
		if strings.Contains(err.Error(), "nsfw:") {
			// Get reason
			reason := ""
			splitStr := strings.Split(err.Error(), "nsfw:")
			if len(splitStr) > 1 {
				// "<reason>|<checker>": the checker is only for our logs
				reason = strings.TrimSpace(strings.SplitN(splitStr[1], "|", 2)[0])
			}
			return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("nsfw_prompt"), reason}
		}
		return nil, &initSettings, WorkerInternalServerError()
	}

	// Add channel to sync array (basically a thread-safe map)
	if source != enttypes.SourceTypeWebUI {
		w.SMap.Put(requestId.String(), activeChl)
		defer w.SMap.Delete(requestId.String())
		defer w.QueueThrottler.DecrementBy(1, fmt.Sprintf("g:%s", user.ID.String()))
	}

	// Send live page update
	go func() {
		liveResp := repository.TaskStatusUpdateResponse{
			ForLivePage:     true,
			LivePageMessage: &livePageMsg,
		}
		respBytes, err := json.Marshal(liveResp)
		if err != nil {
			log.Error("Error marshalling sse live response", "err", err)
			return
		}
		err = w.Redis.Client.Publish(w.Redis.Ctx, shared.REDIS_SSE_BROADCAST_CHANNEL, respBytes).Err()
		if err != nil {
			log.Error("Failed to publish live page update", "err", err)
		}
	}()

	// Analytics
	go w.Track.GenerationStarted(user, cogReqBody.Input, source, ipAddress)
	// Set timeout delay for UI
	if source == enttypes.SourceTypeWebUI {
		// Set timeout key
		err = w.Redis.SetCogRequestStreamID(w.Redis.Ctx, requestId.String(), generateReq.StreamID)
		if err != nil {
			// Don't time it out if this fails
			log.Error("Failed to set timeout key", "err", err)
		} else {
			// Start the timeout timer
			go func() {
				// sleep
				time.Sleep(shared.REQUEST_COG_TIMEOUT)
				// this will trigger timeout if it hasnt been finished
				w.Repo.FailCogMessageDueToTimeoutIfTimedOut(requests.CogWebhookMessage{
					Input:  cogReqBody.Input,
					Error:  shared.TIMEOUT_ERROR,
					Status: requests.CogFailed,
				})
			}()
		}

		// Get queued position
		queueLog, err := w.Repo.GetQueuedItems(nil)
		if err != nil {
			log.Error("Error getting queue log", "err", err)
		}

		// Return queued indication
		return &responses.ApiSucceededResponse{
			RemainingCredits: remainingCredits,
			Settings:         initSettings,
			QueuedResponse: &responses.TaskQueuedResponse{
				ID:               requestId.String(),
				UIId:             generateReq.UIId,
				RemainingCredits: remainingCredits,
				WasAutoSubmitted: generateReq.SubmitToGallery,
				IsPublic:         generateReq.SubmitToGallery,
				QueuedId:         queueId,
				QueueItems:       queueLog,
			},
		}, &initSettings, nil
	}

	// Wait for result
	for {
		select {
		case cogMsg := <-activeChl:
			// Always remove from queue log
			_, err := w.Repo.DeleteFromQueueLog(queueId, nil)
			if err != nil {
				log.Error("Error deleting from queue log", "err", err)
			}
			switch cogMsg.Status {
			case requests.CogProcessing:
				err := w.Repo.SetGenerationStarted(requestId.String())
				if err != nil {
					log.Error("Failed to set generate started", "id", requestId, "err", err)
					return nil, &initSettings, WorkerInternalServerError()
				}
				// Send live page update
				go func() {
					cogMsg.Input.LivePageData.Status = shared.LivePageProcessing
					now := time.Now()
					cogMsg.Input.LivePageData.StartedAt = &now
					liveResp := repository.TaskStatusUpdateResponse{
						ForLivePage:     true,
						LivePageMessage: cogMsg.Input.LivePageData,
					}
					respBytes, err := json.Marshal(liveResp)
					if err != nil {
						log.Error("Error marshalling sse live response", "err", err)
						return
					}
					err = w.Redis.Client.Publish(w.Redis.Ctx, shared.REDIS_SSE_BROADCAST_CHANNEL, respBytes).Err()
					if err != nil {
						log.Error("Failed to publish live page update", "err", err)
					}
				}()
			case requests.CogSucceeded:
				// Every image was flagged by the output check: NSFW, not refunded
				if len(cogMsg.Output.Images) == 0 && cogMsg.NSFWCount > 0 {
					err := w.Repo.SetGenerationFailed(requestId.String(), shared.NSFW_ERROR, cogMsg.NSFWCount, nil)
					if err != nil {
						log.Error("Failed to set generation failed", "id", requestId, "err", err)
					}
					return nil, &initSettings, &WorkerError{http.StatusBadRequest, fmt.Errorf("nsfw_output"), ""}
				}
				outputs, err := w.Repo.SetGenerationSucceeded(requestId.String(), generateReq.Prompt, cogMsg.Input.Prompt, generateReq.NegativePrompt, cogMsg.Input.NegativePrompt, generateReq.SubmitToGallery, cogMsg.Output, cogMsg.NSFWCount)
				if err != nil {
					log.Error("Failed to set generation succeeded", "id", upscale.ID, "err", err)
					return nil, &initSettings, WorkerInternalServerError()
				}
				// Send live page update
				go func() {
					cogMsg.Input.LivePageData.Status = shared.LivePageSucceeded
					now := time.Now()
					cogMsg.Input.LivePageData.CompletedAt = &now
					cogMsg.Input.LivePageData.ActualNumOutputs = len(outputs)
					liveResp := repository.TaskStatusUpdateResponse{
						ForLivePage:     true,
						LivePageMessage: cogMsg.Input.LivePageData,
					}
					respBytes, err := json.Marshal(liveResp)
					if err != nil {
						log.Error("Error marshalling sse live response", "err", err)
						return
					}
					err = w.Redis.Client.Publish(w.Redis.Ctx, shared.REDIS_SSE_BROADCAST_CHANNEL, respBytes).Err()
					if err != nil {
						log.Error("Failed to publish live page update", "err", err)
					}
				}()
				// Analytics
				generation, err := w.Repo.GetGeneration(requestId)
				if err != nil {
					log.Error("Error getting generation for analytics", "err", err)
				}
				// Get durations in seconds
				if generation.StartedAt == nil {
					log.Error("Generation started at is nil", "id", cogMsg.Input.ID)
				}

				// Analytics
				duration := time.Now().Sub(*generation.StartedAt).Seconds()
				qDuration := (*generation.StartedAt).Sub(generation.CreatedAt).Seconds()
				go w.Track.GenerationSucceeded(user, cogMsg.Input, duration, qDuration, source, ipAddress)

				// Format response
				resOutputs := make([]responses.ApiOutput, len(outputs))
				for i, output := range outputs {
					resOutputs[i] = responses.ApiOutput{
						URL:      utils.GetEnv().GetURLFromImagePath(output.ImagePath),
						ImageURL: utils.ToPtr(utils.GetEnv().GetURLFromImagePath(output.ImagePath)),
						ID:       output.ID,
					}
				}

				// Set token used
				if generation.APITokenID != nil {
					err = w.Repo.SetTokenUsedAndIncrementCreditsSpent(int(*generateReq.NumOutputs), *generation.APITokenID)
					if err != nil {
						log.Error("Failed to set token used", "err", err)
					}
				}

				return &responses.ApiSucceededResponse{
					Outputs:          resOutputs,
					RemainingCredits: remainingCredits,
					Settings:         initSettings,
				}, &initSettings, nil
			case requests.CogFailed:
				if err := w.Repo.WithTx(func(tx *ent.Tx) error {
					DB := tx.Client()
					err := w.Repo.SetGenerationFailed(requestId.String(), cogMsg.Error, cogMsg.NSFWCount, DB)
					if err != nil {
						log.Error("Failed to set generation failed", "id", upscale.ID, "err", err)
						return err
					}
					// Send live page update
					go func() {
						cogMsg.Input.LivePageData.Status = shared.LivePageFailed
						now := time.Now()
						cogMsg.Input.LivePageData.CompletedAt = &now
						liveResp := repository.TaskStatusUpdateResponse{
							ForLivePage:     true,
							LivePageMessage: cogMsg.Input.LivePageData,
						}
						respBytes, err := json.Marshal(liveResp)
						if err != nil {
							log.Error("Error marshalling sse live response", "err", err)
							return
						}
						err = w.Redis.Client.Publish(w.Redis.Ctx, shared.REDIS_SSE_BROADCAST_CHANNEL, respBytes).Err()
						if err != nil {
							log.Error("Failed to publish live page update", "err", err)
						}
					}()
					// Analytics
					duration := time.Now().Sub(cogMsg.Input.LivePageData.CreatedAt).Seconds()
					go w.Track.GenerationFailed(user, cogMsg.Input, duration, cogMsg.Error, source, ipAddress)
					// Refund credits
					_, err = w.Repo.RefundCreditsToUser(user.ID, *generateReq.NumOutputs, DB)
					if err != nil {
						log.Error("Failed to refund credits", "err", err)
						return err
					}
					return nil
				}); err != nil {
					log.Error("Failed to set generation failed", "id", requestId, "err", err)
					return nil, &initSettings, WorkerInternalServerError()
				}

				return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf("%s", cogMsg.Error), ""}
			}
		case <-time.After(shared.REQUEST_COG_TIMEOUT):
			_, err := w.Repo.DeleteFromQueueLog(queueId, nil)
			if err != nil {
				log.Error("Error deleting from queue log", "err", err)
			}
			if err := w.Repo.WithTx(func(tx *ent.Tx) error {
				DB := tx.Client()
				err := w.Repo.SetGenerationFailed(requestId.String(), shared.TIMEOUT_ERROR, 0, DB)
				if err != nil {
					log.Error("Failed to set generation failed", "id", upscale.ID, "err", err)
				}
				// Refund credits
				_, err = w.Repo.RefundCreditsToUser(user.ID, *generateReq.NumOutputs, DB)
				if err != nil {
					log.Error("Failed to refund credits", "err", err)
					return err
				}
				return nil
			}); err != nil {
				log.Error("Failed to set generation failed", "id", requestId, "err", err)
				return nil, &initSettings, WorkerInternalServerError()
			}

			return nil, &initSettings, &WorkerError{http.StatusInternalServerError, fmt.Errorf(shared.TIMEOUT_ERROR), ""}
		}
	}
}
