package shared

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestDefaultPromptStrength(t *testing.T) {
	assert.Equal(t, float32(0.7), DefaultPromptStrength(uuid.MustParse("757aac6d-7d2d-41a5-9a62-24ae4f19353d")))
	assert.Equal(t, DEFAULT_GENERATE_PROMPT_STRENGTH, DefaultPromptStrength(uuid.New()))
}
