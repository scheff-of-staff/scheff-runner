package llm

import (
	"context"
	"strings"
)

// Labels tie a model call to what it was for, so the gateway's spend log
// can be read per project, per run and per stage (Scheff contracts,
// "Usage labels"). Tags are `key:value` strings; Session names the run.
// They ride the context into JSON and leave as the gateway's headers
// `x-litellm-tags` and `x-litellm-session-id`. Nothing in them reaches
// the model: they are headers, never part of the request body.
type Labels struct {
	Tags    []string
	Session string
}

type labelsKey struct{}

// WithLabels returns ctx carrying l. A later WithLabels replaces the
// labels wholesale.
func WithLabels(ctx context.Context, l Labels) context.Context {
	return context.WithValue(ctx, labelsKey{}, l)
}

// LabelsFrom returns the labels ctx carries, or none.
func LabelsFrom(ctx context.Context) Labels {
	l, _ := ctx.Value(labelsKey{}).(Labels)
	return l
}

// WithStage returns ctx whose labels carry stage as their one stage tag,
// in place of any earlier one. The labels ctx itself carries are left
// as they were.
func WithStage(ctx context.Context, stage string) context.Context {
	l := LabelsFrom(ctx)
	tags := make([]string, 0, len(l.Tags)+1)
	for _, t := range l.Tags {
		if !strings.HasPrefix(t, "stage:") {
			tags = append(tags, t)
		}
	}
	l.Tags = append(tags, "stage:"+stage)
	return WithLabels(ctx, l)
}
