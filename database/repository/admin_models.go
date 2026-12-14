package repository

import (
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/database/ent/generation"
	"github.com/stablecog/sc-go/database/ent/generationmodel"
	"github.com/stablecog/sc-go/database/ent/scheduler"
	"github.com/stablecog/sc-go/database/ent/upscale"
	"github.com/stablecog/sc-go/database/ent/upscalemodel"
)

// Adding and removing generation and upscale models, for the admin routes.

var (
	// ErrModelNameTaken: another model of the same kind already has this name_in_worker.
	ErrModelNameTaken = errors.New("a model with this name_in_worker already exists")
	// ErrSchedulerNameTaken: another scheduler already has this name_in_worker.
	ErrSchedulerNameTaken = errors.New("a scheduler with this name_in_worker already exists")
	// ErrModelIsDefault: the default model can't be removed; make another one the default first.
	ErrModelIsDefault = errors.New("the default model can't be removed; make another model the default first")
	// ErrSchedulerIsDefault: the global default scheduler can't be removed.
	ErrSchedulerIsDefault = errors.New("the default scheduler can't be removed")
	// ErrSchedulerInUse: removing the scheduler would delete generations or break models using it.
	ErrSchedulerInUse = errors.New("the scheduler is used by generations or models; take it off the models first, and a scheduler with generations can't be removed, since that would delete them")
	// ErrModelHasHistory: removing the model would delete the generations or upscales made with it.
	ErrModelHasHistory = errors.New("the model has generations or upscales, and removing it would delete them; deactivate and hide it instead")
)

// ErrUnknownScheduler names a scheduler ID that doesn't exist.
type ErrUnknownScheduler struct{ ID uuid.UUID }

func (e *ErrUnknownScheduler) Error() string { return fmt.Sprintf("no scheduler with id %s", e.ID) }

type CreateGenerationModelInput struct {
	ID                    *uuid.UUID
	NameInWorker          string
	ShortName             string
	DefaultSchedulerID    uuid.UUID
	SchedulerIDs          []uuid.UUID
	DefaultWidth          *int32
	DefaultHeight         *int32
	DefaultInferenceSteps *int32
	DisplayWeight         *int32
	IsActive              bool
	IsHidden              bool
}

// CreateGenerationModel adds a generation model with its compatible
// schedulers. The default scheduler is always among them.
func (r *Repository) CreateGenerationModel(input *CreateGenerationModelInput) (*ent.GenerationModel, error) {
	schedulerIDs := []uuid.UUID{input.DefaultSchedulerID}
	for _, id := range input.SchedulerIDs {
		if id != input.DefaultSchedulerID && !containsUUID(schedulerIDs, id) {
			schedulerIDs = append(schedulerIDs, id)
		}
	}
	var created *ent.GenerationModel
	err := r.WithTx(func(tx *ent.Tx) error {
		taken, err := tx.GenerationModel.Query().Where(generationmodel.NameInWorkerEQ(input.NameInWorker)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if taken {
			return ErrModelNameTaken
		}
		if err := checkSchedulersExist(r, tx, schedulerIDs); err != nil {
			return err
		}
		create := tx.GenerationModel.Create().
			SetNameInWorker(input.NameInWorker).
			SetShortName(input.ShortName).
			SetDefaultSchedulerID(input.DefaultSchedulerID).
			AddSchedulerIDs(schedulerIDs...).
			SetIsActive(input.IsActive).
			SetIsHidden(input.IsHidden).
			SetIsDefault(false)
		if input.ID != nil {
			create.SetID(*input.ID)
		}
		if input.DefaultWidth != nil {
			create.SetDefaultWidth(*input.DefaultWidth)
		}
		if input.DefaultHeight != nil {
			create.SetDefaultHeight(*input.DefaultHeight)
		}
		if input.DefaultInferenceSteps != nil {
			create.SetDefaultInferenceSteps(*input.DefaultInferenceSteps)
		}
		if input.DisplayWeight != nil {
			create.SetDisplayWeight(*input.DisplayWeight)
		}
		created, err = create.Save(r.Ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.DB.GenerationModel.Query().Where(generationmodel.IDEQ(created.ID)).WithSchedulers().Only(r.Ctx)
}

// DeleteGenerationModel removes a generation model that was never used.
// generations.model_id cascades on delete, so a model with generations is
// refused rather than taking its users' history with it.
func (r *Repository) DeleteGenerationModel(id uuid.UUID) error {
	return r.WithTx(func(tx *ent.Tx) error {
		model, err := tx.GenerationModel.Get(r.Ctx, id)
		if err != nil {
			return err
		}
		if model.IsDefault {
			return ErrModelIsDefault
		}
		used, err := tx.Generation.Query().Where(generation.ModelIDEQ(id)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if used {
			return ErrModelHasHistory
		}
		if err := tx.GenerationModel.UpdateOneID(id).ClearSchedulers().Exec(r.Ctx); err != nil {
			return err
		}
		return tx.GenerationModel.DeleteOneID(id).Exec(r.Ctx)
	})
}

// GetAllUpscaleModelsForAdmin lists every upscale model, hidden and inactive
// ones included.
func (r *Repository) GetAllUpscaleModelsForAdmin() ([]*ent.UpscaleModel, error) {
	return r.DB.UpscaleModel.Query().Order(ent.Asc(upscalemodel.FieldCreatedAt)).All(r.Ctx)
}

type CreateUpscaleModelInput struct {
	ID           *uuid.UUID
	NameInWorker string
	IsActive     bool
	IsHidden     bool
}

func (r *Repository) CreateUpscaleModel(input *CreateUpscaleModelInput) (*ent.UpscaleModel, error) {
	var created *ent.UpscaleModel
	err := r.WithTx(func(tx *ent.Tx) error {
		taken, err := tx.UpscaleModel.Query().Where(upscalemodel.NameInWorkerEQ(input.NameInWorker)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if taken {
			return ErrModelNameTaken
		}
		create := tx.UpscaleModel.Create().
			SetNameInWorker(input.NameInWorker).
			SetIsActive(input.IsActive).
			SetIsHidden(input.IsHidden).
			SetIsDefault(false)
		if input.ID != nil {
			create.SetID(*input.ID)
		}
		created, err = create.Save(r.Ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

type UpdateUpscaleModelInput struct {
	IsActive  *bool
	IsHidden  *bool
	IsDefault *bool
}

// UpdateUpscaleModel changes the given fields. Making a model the default
// clears the flag on every other upscale model in the same transaction.
func (r *Repository) UpdateUpscaleModel(id uuid.UUID, input *UpdateUpscaleModelInput) (*ent.UpscaleModel, error) {
	var updated *ent.UpscaleModel
	err := r.WithTx(func(tx *ent.Tx) error {
		if input.IsDefault != nil && *input.IsDefault {
			if _, err := tx.UpscaleModel.Update().Where(upscalemodel.IDNEQ(id)).SetIsDefault(false).Save(r.Ctx); err != nil {
				return err
			}
		}
		update := tx.UpscaleModel.UpdateOneID(id)
		if input.IsActive != nil {
			update.SetIsActive(*input.IsActive)
		}
		if input.IsHidden != nil {
			update.SetIsHidden(*input.IsHidden)
		}
		if input.IsDefault != nil {
			update.SetIsDefault(*input.IsDefault)
		}
		model, err := update.Save(r.Ctx)
		if err != nil {
			return err
		}
		updated = model
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteUpscaleModel removes an upscale model that was never used.
// upscales.model_id cascades on delete, so a model with upscales is refused.
func (r *Repository) DeleteUpscaleModel(id uuid.UUID) error {
	return r.WithTx(func(tx *ent.Tx) error {
		model, err := tx.UpscaleModel.Get(r.Ctx, id)
		if err != nil {
			return err
		}
		if model.IsDefault {
			return ErrModelIsDefault
		}
		used, err := tx.Upscale.Query().Where(upscale.ModelIDEQ(id)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if used {
			return ErrModelHasHistory
		}
		return tx.UpscaleModel.DeleteOneID(id).Exec(r.Ctx)
	})
}

func containsUUID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func checkSchedulersExist(r *Repository, tx *ent.Tx, ids []uuid.UUID) error {
	existing, err := tx.Scheduler.Query().Where(scheduler.IDIn(ids...)).IDs(r.Ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !containsUUID(existing, id) {
			return &ErrUnknownScheduler{ID: id}
		}
	}
	return nil
}

type CreateSchedulerInput struct {
	ID           *uuid.UUID
	NameInWorker string
	IsActive     bool
	IsHidden     bool
}

func (r *Repository) CreateScheduler(input *CreateSchedulerInput) (*ent.Scheduler, error) {
	var created *ent.Scheduler
	err := r.WithTx(func(tx *ent.Tx) error {
		taken, err := tx.Scheduler.Query().Where(scheduler.NameInWorkerEQ(input.NameInWorker)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if taken {
			return ErrSchedulerNameTaken
		}
		create := tx.Scheduler.Create().
			SetNameInWorker(input.NameInWorker).
			SetIsActive(input.IsActive).
			SetIsHidden(input.IsHidden).
			SetIsDefault(false)
		if input.ID != nil {
			create.SetID(*input.ID)
		}
		created, err = create.Save(r.Ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// DeleteScheduler removes a scheduler nothing uses. generations.scheduler_id
// cascades on delete, generation_models.default_scheduler_id is set null
// (which breaks the model) and model compatibility rows cascade, so any use
// at all is refused.
func (r *Repository) DeleteScheduler(id uuid.UUID) error {
	return r.WithTx(func(tx *ent.Tx) error {
		s, err := tx.Scheduler.Get(r.Ctx, id)
		if err != nil {
			return err
		}
		if s.IsDefault {
			return ErrSchedulerIsDefault
		}
		usedAsDefault, err := tx.GenerationModel.Query().Where(generationmodel.DefaultSchedulerIDEQ(id)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		compatible, err := tx.Scheduler.QueryGenerationModels(s).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if usedAsDefault || compatible {
			return ErrSchedulerInUse
		}
		used, err := tx.Generation.Query().Where(generation.SchedulerIDEQ(id)).Exist(r.Ctx)
		if err != nil {
			return err
		}
		if used {
			return ErrSchedulerInUse
		}
		return tx.Scheduler.DeleteOneID(id).Exec(r.Ctx)
	})
}
