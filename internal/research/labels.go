package research

import (
	"context"

	"github.com/scheff-of-staff/scheff-runner/internal/llm"
)

// atStage marks ctx's usage labels with the stage of the model call about
// to be made: plan, clarify, synthesize, validate, revise or report.
func atStage(ctx context.Context, stage string) context.Context { return llm.WithStage(ctx, stage) }
