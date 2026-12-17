package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// CriteriaStore owns the saved criteria and their append-only versions.
type CriteriaStore interface {
	SaveCriterion(context.Context, predictions.CriterionDraft) (predictions.CriterionVersion, error)
	GetCriterion(context.Context, string, int) (predictions.CriterionVersion, error)
	ListCriteria(context.Context) ([]predictions.CriterionVersion, error)
	SetCriterionState(context.Context, string, string) (predictions.CriterionVersion, error)
}

type criterionGetIn struct {
	Key     string `json:"key"`
	Version int    `json:"version,omitempty" jsonschema:"Version number. Omit for the latest version."`
}

type criterionStateIn struct {
	Key   string `json:"key"`
	State string `json:"state" jsonschema:"draft, active or paused."`
}

type criteriaListOut struct {
	Criteria []predictions.CriterionVersion `json:"criteria"`
}

const criterionStateMeaning = " Draft and paused do nothing. Active means a future mock runner may use this version. No runner reads it today. Any future runner orders go only to this version's mock_account, never to a live account."

func criteriaTools(store CriteriaStore) []tool {
	return []tool{
		criterionTool("criterion_save", "Save a complete criterion as a new version. A key identifies the criterion. Use kr with kiwoom_mock, us with kiwoom_mock_us or alpaca_paper, or binance with binance_spot_demo. Use a fraction (0.01 = 1%) or fixed_amount for risk."+criterionStateMeaning, false, store.SaveCriterion),
		criterionTool("criterion_get", "Get the latest or a specified version of a criterion by key."+criterionStateMeaning, true,
			func(ctx context.Context, in criterionGetIn) (predictions.CriterionVersion, error) {
				return store.GetCriterion(ctx, in.Key, in.Version)
			}),
		criterionTool("criterion_list", "List the latest version of each criterion, ordered by key."+criterionStateMeaning, true,
			func(ctx context.Context, _ struct{}) (criteriaListOut, error) {
				items, err := store.ListCriteria(ctx)
				if items == nil {
					items = []predictions.CriterionVersion{}
				}
				return criteriaListOut{Criteria: items}, err
			}),
		criterionTool("criterion_set_state", "Append a copy of the latest version with the supplied draft, active or paused state."+criterionStateMeaning, false,
			func(ctx context.Context, in criterionStateIn) (predictions.CriterionVersion, error) {
				return store.SetCriterionState(ctx, in.Key, in.State)
			}),
	}
}

// Decode here so malformed inputs and domain validation share the same closed
// tool error contract. The SDK's typed adapter reports schema errors itself.
func criterionTool[In, Out any](name, description string, readOnly bool, call func(context.Context, In) (Out, error)) tool {
	return tool{name, func(s *gmcp.Server, _ Retro) {
		schema, err := jsonschema.For[In](nil)
		if err != nil {
			panic(err)
		}
		destructive := false
		s.AddTool(&gmcp.Tool{
			Name: name, Description: description, InputSchema: schema,
			Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: &destructive},
		}, func(ctx context.Context, req *gmcp.CallToolRequest) (*gmcp.CallToolResult, error) {
			raw := bytes.TrimSpace(req.Params.Arguments)
			if len(raw) == 0 {
				raw = []byte("{}")
			}
			if raw[0] != '{' {
				return criterionToolError(predictions.CriterionInvalidArgument), nil
			}
			var in In
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&in); err != nil {
				var code predictions.CriterionError
				if !errors.As(err, &code) {
					code = predictions.CriterionInvalidArgument
				}
				return criterionToolError(code), nil
			}
			out, err := call(ctx, in)
			if err != nil {
				return criterionToolError(err), nil
			}
			encoded, err := json.Marshal(out)
			if err != nil {
				return criterionToolError(err), nil
			}
			return &gmcp.CallToolResult{
				StructuredContent: out,
				Content:           []gmcp.Content{&gmcp.TextContent{Text: string(encoded)}},
			}, nil
		})
	}}
}

func criterionToolError(err error) *gmcp.CallToolResult {
	code := predictions.CriterionStoreUnavailable
	errors.As(err, &code)
	return &gmcp.CallToolResult{
		IsError:           true,
		StructuredContent: map[string]string{"code": code.Error()},
		Content:           []gmcp.Content{&gmcp.TextContent{Text: code.Error()}},
	}
}
