package shared

import "github.com/google/uuid"

// Default image to image prompt strength for models where DEFAULT_GENERATE_PROMPT_STRENGTH
// doesn't suit. Z-Image Turbo runs few steps, so 0.5 barely changes the image; at 0.7 the
// prompt lands and the composition stays. Keep in sync with initImageStrengthDefault in the
// website's generationModels.ts (image strength = 100 - prompt strength * 100).
var MODEL_PROMPT_STRENGTH_DEFAULTS = map[uuid.UUID]float32{
	uuid.MustParse("757aac6d-7d2d-41a5-9a62-24ae4f19353d"): 0.7, // Z-Image Turbo
	uuid.MustParse("40d93dd0-a93d-476f-9d38-30e4107a9125"): 0.8, // ERNIE-Image Turbo: keeps the layout better, edits land at 0.8
}

// DefaultPromptStrength is the prompt strength used when an image to image request leaves it out.
func DefaultPromptStrength(modelId uuid.UUID) float32 {
	if v, ok := MODEL_PROMPT_STRENGTH_DEFAULTS[modelId]; ok {
		return v
	}
	return DEFAULT_GENERATE_PROMPT_STRENGTH
}
