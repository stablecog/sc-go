package repository

import (
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/apitoken"
	"github.com/stablecog/sc-go/database/ent/generation"
	"github.com/stablecog/sc-go/database/ent/generationoutput"
	"github.com/stablecog/sc-go/database/ent/generationmodel"
	"github.com/stablecog/sc-go/database/ent/upscale"
	"github.com/stablecog/sc-go/database/ent/user"
	"github.com/stablecog/sc-go/database/ent/voiceover"
	"github.com/stablecog/sc-go/utils"
)

// Queries behind the admin endpoints (and the admin MCP tools that call them).

type AdminUserAPIToken struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	ShortString  string     `json:"short_string"`
	Uses         int        `json:"uses"`
	CreditsSpent int        `json:"credits_spent"`
	IsClient     bool       `json:"is_client"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

type AdminUserCounts struct {
	Generations       int `json:"generations"`
	GenerationOutputs int `json:"generation_outputs"`
	Upscales          int `json:"upscales"`
	Voiceovers        int `json:"voiceovers"`
}

type AdminUserDetail struct {
	ID                     uuid.UUID                 `json:"id"`
	Email                  string                    `json:"email"`
	Username               string                    `json:"username"`
	Roles                  []string                  `json:"roles"`
	StripeCustomerID       string                    `json:"stripe_customer_id"`
	ActiveProductID        *string                   `json:"active_product_id,omitempty"`
	HighestProductID       *string                   `json:"highest_product_id,omitempty"`
	HighestPriceID         *string                   `json:"highest_price_id,omitempty"`
	CancelsAt              *time.Time                `json:"cancels_at,omitempty"`
	RenewsAt               *time.Time                `json:"renews_at,omitempty"`
	CreatedAt              time.Time                 `json:"created_at"`
	LastSignInAt           *time.Time                `json:"last_sign_in_at,omitempty"`
	LastSeenAt             time.Time                 `json:"last_seen_at"`
	BannedAt               *time.Time                `json:"banned_at,omitempty"`
	ScheduledForDeletionOn *time.Time                `json:"scheduled_for_deletion_on,omitempty"`
	DataDeletedAt          *time.Time                `json:"data_deleted_at,omitempty"`
	UsernameChangedAt      *time.Time                `json:"username_changed_at,omitempty"`
	WantsEmail             *bool                     `json:"wants_email,omitempty"`
	DiscordLinked          bool                      `json:"discord_linked"`
	RemainingCredits       int                       `json:"remaining_credits"`
	Credits                []*UserCreditsQueryResult `json:"credits"`
	Counts                 AdminUserCounts           `json:"counts"`
	APITokens              []AdminUserAPIToken       `json:"api_tokens"`
}

// GetAdminUserDetail returns everything support needs to know about a user,
// or nil when there is no such user.
func (r *Repository) GetAdminUserDetail(userID uuid.UUID) (*AdminUserDetail, error) {
	u, err := r.DB.User.Query().Where(user.IDEQ(userID)).WithRoles().Only(r.Ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	detail := &AdminUserDetail{
		ID:                     u.ID,
		Email:                  u.Email,
		Username:               u.Username,
		Roles:                  []string{},
		StripeCustomerID:       u.StripeCustomerID,
		ActiveProductID:        u.ActiveProductID,
		HighestProductID:       u.StripeHighestProductID,
		HighestPriceID:         u.StripeHighestPriceID,
		CancelsAt:              u.StripeCancelsAt,
		RenewsAt:               u.StripeRenewsAt,
		CreatedAt:              u.CreatedAt,
		LastSignInAt:           u.LastSignInAt,
		LastSeenAt:             u.LastSeenAt,
		BannedAt:               u.BannedAt,
		ScheduledForDeletionOn: u.ScheduledForDeletionOn,
		DataDeletedAt:          u.DataDeletedAt,
		UsernameChangedAt:      u.UsernameChangedAt,
		WantsEmail:             u.WantsEmail,
		DiscordLinked:          u.DiscordID != nil && *u.DiscordID != "",
		Credits:                []*UserCreditsQueryResult{},
		APITokens:              []AdminUserAPIToken{},
	}
	for _, role := range u.Edges.Roles {
		detail.Roles = append(detail.Roles, role.Name)
	}

	credits, err := r.GetCreditsForUser(userID)
	if err != nil {
		return nil, err
	}
	if credits != nil {
		detail.Credits = credits
	}
	for _, c := range credits {
		detail.RemainingCredits += int(c.RemainingAmount)
	}

	if detail.Counts.Generations, err = r.DB.Generation.Query().Where(generation.UserID(userID)).Count(r.Ctx); err != nil {
		return nil, err
	}
	if detail.Counts.GenerationOutputs, err = r.DB.Generation.Query().Where(generation.UserID(userID)).QueryGenerationOutputs().Count(r.Ctx); err != nil {
		return nil, err
	}
	if detail.Counts.Upscales, err = r.DB.Upscale.Query().Where(upscale.UserID(userID)).Count(r.Ctx); err != nil {
		return nil, err
	}
	if detail.Counts.Voiceovers, err = r.DB.Voiceover.Query().Where(voiceover.UserID(userID)).Count(r.Ctx); err != nil {
		return nil, err
	}

	tokens, err := r.DB.ApiToken.Query().
		Where(apitoken.UserID(userID), apitoken.IsActive(true)).
		Order(ent.Desc(apitoken.FieldCreatedAt)).
		All(r.Ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range tokens {
		detail.APITokens = append(detail.APITokens, AdminUserAPIToken{
			ID:           t.ID,
			Name:         t.Name,
			ShortString:  t.ShortString,
			Uses:         t.Uses,
			CreditsSpent: t.CreditsSpent,
			IsClient:     t.AuthClientID != nil,
			LastUsedAt:   t.LastUsedAt,
			CreatedAt:    t.CreatedAt,
		})
	}
	return detail, nil
}

type AdminStatusCounts struct {
	Total     int `json:"total"`
	Queued    int `json:"queued"`
	Started   int `json:"started"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

type AdminFailureReason struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type AdminActivity struct {
	Since                    time.Time            `json:"since"`
	NewUsers                 int                  `json:"new_users"`
	ActiveUsers              int                  `json:"active_users"`
	Generations              AdminStatusCounts    `json:"generations"`
	Upscales                 AdminStatusCounts    `json:"upscales"`
	Voiceovers               AdminStatusCounts    `json:"voiceovers"`
	TopGenerationFailures    []AdminFailureReason `json:"top_generation_failures"`
	GenerationsByModel       map[string]int       `json:"generations_by_model"`
	GenerationsViaAPI        int                  `json:"generations_via_api"`
	AverageQueueTimeSeconds  float64              `json:"average_queue_time_seconds"`
	AverageGenerationSeconds float64              `json:"average_generation_seconds"`
}

type statusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

func toStatusCounts(rows []statusCount) AdminStatusCounts {
	var counts AdminStatusCounts
	for _, row := range rows {
		counts.Total += row.Count
		switch row.Status {
		case "queued":
			counts.Queued = row.Count
		case "started":
			counts.Started = row.Count
		case "succeeded":
			counts.Succeeded = row.Count
		case "failed":
			counts.Failed = row.Count
		}
	}
	return counts
}

// GetAdminActivity summarizes what happened since a point in time.
func (r *Repository) GetAdminActivity(since time.Time) (*AdminActivity, error) {
	activity := &AdminActivity{Since: since, TopGenerationFailures: []AdminFailureReason{}, GenerationsByModel: map[string]int{}}
	var err error

	if activity.NewUsers, err = r.DB.User.Query().Where(user.CreatedAtGTE(since)).Count(r.Ctx); err != nil {
		return nil, err
	}
	if activity.ActiveUsers, err = r.DB.User.Query().Where(user.LastSeenAtGTE(since)).Count(r.Ctx); err != nil {
		return nil, err
	}

	var rows []statusCount
	if err = r.DB.Generation.Query().Where(generation.CreatedAtGTE(since)).
		GroupBy(generation.FieldStatus).Aggregate(ent.Count()).Scan(r.Ctx, &rows); err != nil {
		return nil, err
	}
	activity.Generations = toStatusCounts(rows)

	rows = nil
	if err = r.DB.Upscale.Query().Where(upscale.CreatedAtGTE(since)).
		GroupBy(upscale.FieldStatus).Aggregate(ent.Count()).Scan(r.Ctx, &rows); err != nil {
		return nil, err
	}
	activity.Upscales = toStatusCounts(rows)

	rows = nil
	if err = r.DB.Voiceover.Query().Where(voiceover.CreatedAtGTE(since)).
		GroupBy(voiceover.FieldStatus).Aggregate(ent.Count()).Scan(r.Ctx, &rows); err != nil {
		return nil, err
	}
	activity.Voiceovers = toStatusCounts(rows)

	var failures []struct {
		FailureReason *string `json:"failure_reason"`
		Count         int     `json:"count"`
	}
	if err = r.DB.Generation.Query().
		Where(generation.CreatedAtGTE(since), generation.StatusEQ(generation.StatusFailed)).
		GroupBy(generation.FieldFailureReason).Aggregate(ent.Count()).Scan(r.Ctx, &failures); err != nil {
		return nil, err
	}
	for _, f := range failures {
		reason := "unknown"
		if f.FailureReason != nil && *f.FailureReason != "" {
			reason = *f.FailureReason
		}
		activity.TopGenerationFailures = append(activity.TopGenerationFailures, AdminFailureReason{Reason: reason, Count: f.Count})
	}
	sort.Slice(activity.TopGenerationFailures, func(i, j int) bool {
		return activity.TopGenerationFailures[i].Count > activity.TopGenerationFailures[j].Count
	})
	if len(activity.TopGenerationFailures) > 10 {
		activity.TopGenerationFailures = activity.TopGenerationFailures[:10]
	}

	var byModel []struct {
		ModelID uuid.UUID `json:"model_id"`
		Count   int       `json:"count"`
	}
	if err = r.DB.Generation.Query().Where(generation.CreatedAtGTE(since)).
		GroupBy(generation.FieldModelID).Aggregate(ent.Count()).Scan(r.Ctx, &byModel); err != nil {
		return nil, err
	}
	if len(byModel) > 0 {
		models, err := r.DB.GenerationModel.Query().Select(generationmodel.FieldID, generationmodel.FieldNameInWorker).All(r.Ctx)
		if err != nil {
			return nil, err
		}
		names := make(map[uuid.UUID]string, len(models))
		for _, m := range models {
			names[m.ID] = m.NameInWorker
		}
		for _, row := range byModel {
			name, ok := names[row.ModelID]
			if !ok {
				name = row.ModelID.String()
			}
			activity.GenerationsByModel[name] += row.Count
		}
	}

	if activity.GenerationsViaAPI, err = r.DB.Generation.Query().
		Where(generation.CreatedAtGTE(since), generation.APITokenIDNotNil()).Count(r.Ctx); err != nil {
		return nil, err
	}

	// Timing over the most recent successful generations in the window.
	recent, err := r.DB.Generation.Query().
		Select(generation.FieldCreatedAt, generation.FieldStartedAt, generation.FieldCompletedAt).
		Where(generation.CreatedAtGTE(since), generation.StatusEQ(generation.StatusSucceeded), generation.StartedAtNotNil(), generation.CompletedAtNotNil()).
		Order(ent.Desc(generation.FieldCreatedAt)).
		Limit(1000).
		All(r.Ctx)
	if err != nil {
		return nil, err
	}
	if len(recent) > 0 {
		var queued, running float64
		for _, g := range recent {
			queued += g.StartedAt.Sub(g.CreatedAt).Seconds()
			running += g.CompletedAt.Sub(*g.StartedAt).Seconds()
		}
		activity.AverageQueueTimeSeconds = queued / float64(len(recent))
		activity.AverageGenerationSeconds = running / float64(len(recent))
	}
	return activity, nil
}

type AdminUserTotals struct {
	Users       int `json:"users"`
	Subscribers int `json:"subscribers"`
	Banned      int `json:"banned"`
}

func (r *Repository) GetAdminUserTotals() (*AdminUserTotals, error) {
	totals := &AdminUserTotals{}
	var err error
	if totals.Users, err = r.DB.User.Query().Count(r.Ctx); err != nil {
		return nil, err
	}
	if totals.Subscribers, err = r.GetNSubscribers(); err != nil {
		return nil, err
	}
	if totals.Banned, err = r.DB.User.Query().Where(user.BannedAtNotNil()).Count(r.Ctx); err != nil {
		return nil, err
	}
	return totals, nil
}

// GetAllGenerationModelsForAdmin lists every generation model, hidden and
// inactive ones included.
func (r *Repository) GetAllGenerationModelsForAdmin() ([]*ent.GenerationModel, error) {
	return r.DB.GenerationModel.Query().WithSchedulers().Order(ent.Desc(generationmodel.FieldDisplayWeight)).All(r.Ctx)
}

type UpdateGenerationModelInput struct {
	IsActive      *bool
	IsHidden      *bool
	IsDefault     *bool
	RunpodActive  *bool
	DisplayWeight *int32
	ShortName     *string
	// DefaultSchedulerID is always added to the compatible schedulers.
	DefaultSchedulerID *uuid.UUID
	// SchedulerIDs, when set, replaces the compatible schedulers.
	SchedulerIDs          []uuid.UUID
	DefaultWidth          *int32
	DefaultHeight         *int32
	DefaultInferenceSteps *int32
}

// UpdateGenerationModel changes the given fields. Making a model the default
// clears the flag on every other model in the same transaction. The model's
// default scheduler always stays among its compatible schedulers.
func (r *Repository) UpdateGenerationModel(id uuid.UUID, input *UpdateGenerationModelInput) (*ent.GenerationModel, error) {
	err := r.WithTx(func(tx *ent.Tx) error {
		current, err := tx.GenerationModel.Query().Where(generationmodel.IDEQ(id)).WithSchedulers().Only(r.Ctx)
		if err != nil {
			return err
		}
		if input.IsDefault != nil && *input.IsDefault {
			if _, err := tx.GenerationModel.Update().Where(generationmodel.IDNEQ(id)).SetIsDefault(false).Save(r.Ctx); err != nil {
				return err
			}
		}
		update := tx.GenerationModel.UpdateOneID(id)
		if input.IsActive != nil {
			update.SetIsActive(*input.IsActive)
		}
		if input.IsHidden != nil {
			update.SetIsHidden(*input.IsHidden)
		}
		if input.IsDefault != nil {
			update.SetIsDefault(*input.IsDefault)
		}
		if input.RunpodActive != nil {
			update.SetRunpodActive(*input.RunpodActive)
		}
		if input.DisplayWeight != nil {
			update.SetDisplayWeight(*input.DisplayWeight)
		}
		if input.ShortName != nil {
			update.SetShortName(*input.ShortName)
		}
		if input.DefaultWidth != nil {
			update.SetDefaultWidth(*input.DefaultWidth)
		}
		if input.DefaultHeight != nil {
			update.SetDefaultHeight(*input.DefaultHeight)
		}
		if input.DefaultInferenceSteps != nil {
			update.SetDefaultInferenceSteps(*input.DefaultInferenceSteps)
		}
		if input.DefaultSchedulerID != nil || input.SchedulerIDs != nil {
			defaultID := current.DefaultSchedulerID
			if input.DefaultSchedulerID != nil {
				defaultID = input.DefaultSchedulerID
			}
			wanted := []uuid.UUID{}
			if input.SchedulerIDs != nil {
				wanted = append(wanted, input.SchedulerIDs...)
			} else {
				for _, s := range current.Edges.Schedulers {
					wanted = append(wanted, s.ID)
				}
			}
			ids := []uuid.UUID{}
			if defaultID != nil {
				ids = append(ids, *defaultID)
			}
			for _, sid := range wanted {
				if !containsUUID(ids, sid) {
					ids = append(ids, sid)
				}
			}
			if err := checkSchedulersExist(r, tx, ids); err != nil {
				return err
			}
			if defaultID != nil {
				update.SetDefaultSchedulerID(*defaultID)
			}
			update.ClearSchedulers().AddSchedulerIDs(ids...)
		}
		_, err = update.Save(r.Ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.DB.GenerationModel.Query().Where(generationmodel.IDEQ(id)).WithSchedulers().Only(r.Ctx)
}

type AdminGenerationOutput struct {
	ID                     uuid.UUID  `json:"id"`
	GenerationID           uuid.UUID  `json:"generation_id"`
	ImageURL               string     `json:"image_url"`
	UpscaledImageURL       string     `json:"upscaled_image_url,omitempty"`
	GalleryStatus          string     `json:"gallery_status"`
	IsPublic               bool       `json:"is_public"`
	IsFavorited            bool       `json:"is_favorited"`
	LikeCount              int        `json:"like_count"`
	NsfwScore              float32    `json:"nsfw_score"`
	CheckedForNsfw         bool       `json:"checked_for_nsfw"`
	AestheticRatingScore   float32    `json:"aesthetic_rating_score"`
	AestheticArtifactScore float32    `json:"aesthetic_artifact_score"`
	DeletedAt              *time.Time `json:"deleted_at,omitempty"`
	CreatedAt              time.Time  `json:"created_at"`
	Prompt                 string     `json:"prompt"`
	NegativePrompt         string     `json:"negative_prompt,omitempty"`
	ModelID                uuid.UUID  `json:"model_id"`
	ModelName              string     `json:"model_name,omitempty"`
	Width                  int32      `json:"width"`
	Height                 int32      `json:"height"`
	InferenceSteps         int32      `json:"inference_steps"`
	GuidanceScale          float32    `json:"guidance_scale"`
	Seed                   int        `json:"seed"`
	WasAutoSubmitted       bool       `json:"was_auto_submitted"`
	ViaAPI                 bool       `json:"via_api"`
	UserID                 uuid.UUID  `json:"user_id"`
	Username               string     `json:"username,omitempty"`
	UserEmail              string     `json:"user_email,omitempty"`
}

// GetAdminGenerationOutput returns one output with its generation, prompt,
// model and owner, or nil when there is no such output.
func (r *Repository) GetAdminGenerationOutput(id uuid.UUID) (*AdminGenerationOutput, error) {
	output, err := r.DB.GenerationOutput.Query().
		Where(generationoutput.IDEQ(id)).
		WithGenerations(func(gq *ent.GenerationQuery) {
			gq.WithPrompt()
			gq.WithNegativePrompt()
			gq.WithUser()
			gq.WithGenerationModel()
		}).
		Only(r.Ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g := output.Edges.Generations
	result := &AdminGenerationOutput{
		ID:                     output.ID,
		GenerationID:           output.GenerationID,
		ImageURL:               utils.GetEnv().GetURLFromImagePath(output.ImagePath),
		GalleryStatus:          string(output.GalleryStatus),
		IsPublic:               output.IsPublic,
		IsFavorited:            output.IsFavorited,
		LikeCount:              output.LikeCount,
		NsfwScore:              output.NsfwScore,
		CheckedForNsfw:         output.CheckedForNsfw,
		AestheticRatingScore:   output.AestheticRatingScore,
		AestheticArtifactScore: output.AestheticArtifactScore,
		DeletedAt:              output.DeletedAt,
		CreatedAt:              output.CreatedAt,
	}
	if output.UpscaledImagePath != nil {
		result.UpscaledImageURL = utils.GetEnv().GetURLFromImagePath(*output.UpscaledImagePath)
	}
	if g != nil {
		result.ModelID = g.ModelID
		result.Width = g.Width
		result.Height = g.Height
		result.InferenceSteps = g.InferenceSteps
		result.GuidanceScale = g.GuidanceScale
		result.Seed = g.Seed
		result.WasAutoSubmitted = g.WasAutoSubmitted
		result.ViaAPI = g.APITokenID != nil
		result.UserID = g.UserID
		if g.Edges.Prompt != nil {
			result.Prompt = g.Edges.Prompt.Text
		}
		if g.Edges.NegativePrompt != nil {
			result.NegativePrompt = g.Edges.NegativePrompt.Text
		}
		if g.Edges.User != nil {
			result.Username = g.Edges.User.Username
			result.UserEmail = g.Edges.User.Email
		}
		if g.Edges.GenerationModel != nil {
			result.ModelName = g.Edges.GenerationModel.NameInWorker
		}
	}
	return result, nil
}
