// Package tool defines what a model-callable tool is, independent of the model
// library: the built-in tools and MCP tools are written against this, and one
// adapter in the loop package presents them to the library.
package tool

import (
	"context"
	"encoding/json"
	"fmt"
)

type Tool struct {
	Name        string
	Description string
	Parameters  Schema
	Run         func(ctx context.Context, input json.RawMessage) Result
}

// Schema is the JSON Schema of a tool's input object.
type Schema struct {
	Properties map[string]any
	Required   []string
}

// Result is what the model sees. A failed call is still a result: the model
// reads the message and decides what to do next.
type Result struct {
	Text    string
	IsError bool
}

func Text(s string) Result { return Result{Text: s} }

func Errorf(format string, args ...any) Result {
	return Result{Text: fmt.Sprintf(format, args...), IsError: true}
}

// New builds a tool whose input decodes into In.
func New[In any](name, description string, schema Schema, run func(context.Context, In) (string, error)) Tool {
	return Tool{
		Name:        name,
		Description: description,
		Parameters:  schema,
		Run: func(ctx context.Context, raw json.RawMessage) Result {
			var in In
			if err := json.Unmarshal(raw, &in); err != nil {
				return Errorf("invalid input for %s: %v", name, err)
			}
			out, err := run(ctx, in)
			if err != nil {
				return Errorf("%v", err)
			}
			return Text(out)
		},
	}
}

func String(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func Integer(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func Boolean(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}
