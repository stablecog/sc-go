package requests

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stablecog/sc-go/database/ent"
	"github.com/stablecog/sc-go/shared"
	"github.com/stablecog/sc-go/utils"
	"github.com/stretchr/testify/assert"
)

func TestValidateUpscaleModel(t *testing.T) {
	retired := &ent.UpscaleModel{ID: uuid.New(), NameInWorker: "AuraSR", IsActive: false, IsHidden: true}
	current := &ent.UpscaleModel{ID: uuid.New(), NameInWorker: "Nomos2", IsActive: true, IsDefault: true}
	shared.GetCache().UpdateUpscaleModels([]*ent.UpscaleModel{retired, current})
	input := "https://example.com/image.png"

	// No model given: the default
	req := CreateUpscaleRequest{Input: input}
	assert.Nil(t, req.Validate(true))
	assert.Equal(t, current.ID, *req.ModelId)

	// An active model: kept
	req = CreateUpscaleRequest{Input: input, ModelId: utils.ToPtr(current.ID)}
	assert.Nil(t, req.Validate(true))
	assert.Equal(t, current.ID, *req.ModelId)

	// A retired model: replaced by the default
	req = CreateUpscaleRequest{Input: input, ModelId: utils.ToPtr(retired.ID)}
	assert.Nil(t, req.Validate(true))
	assert.Equal(t, current.ID, *req.ModelId)

	// An unknown model: rejected
	req = CreateUpscaleRequest{Input: input, ModelId: utils.ToPtr(uuid.New())}
	assert.EqualError(t, req.Validate(true), "invalid_model_id")

	// A retired model with no active default: rejected
	shared.GetCache().UpdateUpscaleModels([]*ent.UpscaleModel{retired})
	req = CreateUpscaleRequest{Input: input, ModelId: utils.ToPtr(retired.ID)}
	assert.EqualError(t, req.Validate(true), "invalid_model_id")
}
