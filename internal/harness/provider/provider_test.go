package provider

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openrouter"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestOpenResolvesEachKindOfProvider(t *testing.T) {
	keys := env(map[string]string{"ANTHROPIC_API_KEY": "a", "OPENAI_API_KEY": "o", "OPENROUTER_API_KEY": "r", "LOCAL_LLM_API_KEY": "l"})
	for _, tc := range []struct {
		spec       contract.Spec
		wantModel  string
		wantCached bool
	}{
		{contract.Spec{Model: "anthropic/claude-sonnet-5-5", Effort: "high"}, "claude-sonnet-5-5", true},
		{contract.Spec{Model: "openai/gpt-5.2", Effort: "low"}, "gpt-5.2", false},
		{contract.Spec{Model: "openrouter/anthropic/claude-sonnet-5-5"}, "anthropic/claude-sonnet-5-5", true},
		{contract.Spec{Model: "openrouter/moonshotai/kimi-k2", Effort: "medium"}, "moonshotai/kimi-k2", false},
		{contract.Spec{Model: "local-llm/qwen", BaseURL: "http://127.0.0.1:1/v1"}, "qwen", false},
	} {
		t.Run(tc.spec.Model, func(t *testing.T) {
			model, err := Open(context.Background(), tc.spec, keys)
			if err != nil {
				t.Fatal(err)
			}
			if model.Model() != tc.wantModel {
				t.Errorf("model id = %q, want %q", model.Model(), tc.wantModel)
			}
			if (model.CacheMarker != nil) != tc.wantCached {
				t.Errorf("cache marker set = %v, want %v", model.CacheMarker != nil, tc.wantCached)
			}
			if tc.spec.Effort != "" && len(model.Options) == 0 {
				t.Errorf("effort %q produced no provider options", tc.spec.Effort)
			}
		})
	}
}

func TestOpenAnthropicSetsAnOutputCeiling(t *testing.T) {
	model, err := Open(context.Background(), contract.Spec{Model: "anthropic/claude-sonnet-5-5"}, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if model.MaxOutputTokens == nil || *model.MaxOutputTokens != anthropicMaxOutputTokens {
		t.Errorf("max output tokens = %v", model.MaxOutputTokens)
	}
	if anthropic.GetCacheControl(model.CacheMarker) == nil {
		t.Errorf("cache marker is not one the Anthropic provider recognizes")
	}
}

func TestOpenRejectsWhatItCannotResolve(t *testing.T) {
	for _, model := range []string{"", "claude", "/model", "anthropic/"} {
		if _, err := Open(context.Background(), contract.Spec{Model: model}, env(nil)); err == nil {
			t.Errorf("Open(%q) succeeded", model)
		}
	}
	_, err := Open(context.Background(), contract.Spec{Model: "nowhere/model"}, env(nil))
	if _, ok := errors.AsType[*UnknownProviderError](err); !ok {
		t.Errorf("err = %v, want an unknown-provider error", err)
	}
}

func TestKeyVariable(t *testing.T) {
	for name, want := range map[string]string{"anthropic": "ANTHROPIC_API_KEY", "local-llm": "LOCAL_LLM_API_KEY"} {
		if got := KeyVariable(name); got != want {
			t.Errorf("KeyVariable(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestCostIsOnlyWhatTheProviderReported(t *testing.T) {
	routed, err := Open(context.Background(), contract.Spec{Model: "openrouter/moonshotai/kimi-k2"}, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	metadata := fantasy.ProviderMetadata{openrouter.Name: &openrouter.ProviderMetadata{Usage: openrouter.UsageAccounting{Cost: 0.0123}}}
	if got := routed.Cost(metadata); got != 0.0123 {
		t.Errorf("openrouter cost = %v", got)
	}
	direct, err := Open(context.Background(), contract.Spec{Model: "anthropic/claude-sonnet-5-5"}, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := direct.Cost(metadata); got != 0 {
		t.Errorf("a provider that reports no cost returned %v", got)
	}
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want contract.FailureKind
	}{
		{&fantasy.ProviderError{StatusCode: 401, Message: "bad key"}, contract.FailureAuth},
		{&fantasy.ProviderError{StatusCode: 403, Message: "forbidden"}, contract.FailureAuth},
		{&fantasy.ProviderError{AuthError: true, Message: "login expired"}, contract.FailureAuth},
		{fmt.Errorf("step failed: %w", &fantasy.ProviderError{StatusCode: 404, Message: "no such model"}), contract.FailureModelNotFound},
		{&fantasy.ProviderError{StatusCode: 529, Message: "overloaded"}, contract.FailureProvider},
		{&UnknownProviderError{Provider: "nowhere"}, contract.FailureModelNotFound},
		{errors.New("connection reset"), contract.FailureProvider},
	} {
		if got := Classify(tc.err); got.Kind != tc.want || got.Message == "" {
			t.Errorf("Classify(%v) = %+v, want kind %s", tc.err, got, tc.want)
		}
	}
}
