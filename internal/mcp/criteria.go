package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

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
		criterionTool("criterion_save", "Save a complete criterion as a new version. A key identifies the criterion. Use kr with kiwoom_mock, us with kiwoom_mock_us or alpaca_paper, or binance with binance_spot_demo. Use a fraction (0.01 = 1%) or fixed_amount for risk."+criterionStateMeaning, false, "criterion_get", store.SaveCriterion, emptyRuleField),
		criterionTool("criterion_get", "Get the latest or a specified version of a criterion by key."+criterionStateMeaning, true, "",
			func(ctx context.Context, in criterionGetIn) (predictions.CriterionVersion, error) {
				return store.GetCriterion(ctx, in.Key, in.Version)
			}),
		criterionTool("criterion_list", "List the latest version of each criterion, ordered by key."+criterionStateMeaning, true, "",
			func(ctx context.Context, _ struct{}) (criteriaListOut, error) {
				items, err := store.ListCriteria(ctx)
				if items == nil {
					items = []predictions.CriterionVersion{}
				}
				return criteriaListOut{Criteria: items}, err
			}),
		criterionTool("criterion_set_state", "Append a copy of the latest version with the supplied draft, active or paused state."+criterionStateMeaning, false, "criterion_get",
			func(ctx context.Context, in criterionStateIn) (predictions.CriterionVersion, error) {
				return store.SetCriterionState(ctx, in.Key, in.State)
			}),
	}
}

// emptyValue reports whether a value a caller gave is "", null or {}.
func emptyValue(raw json.RawMessage) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// givenEmpty reports whether args gives field an empty value. Names match in
// any letter case, as encoding/json matches them.
func givenEmpty(args map[string]json.RawMessage, field string) bool {
	for name, value := range args {
		if strings.EqualFold(name, field) && emptyValue(value) {
			return true
		}
	}
	return false
}

// emptyRuleField names the execution rule that criterion_save was given empty.
// The decoded draft cannot tell that from an omitted rule, which is defaulted.
func emptyRuleField(raw []byte) string {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return "" // the decoder refuses it
	}
	for _, field := range []string{"stop_trigger", "stop_buffer", "partial"} {
		if givenEmpty(args, field) {
			return field
		}
	}
	for name, value := range args {
		var buffer map[string]json.RawMessage
		if !strings.EqualFold(name, "stop_buffer") || json.Unmarshal(value, &buffer) != nil {
			continue
		}
		if givenEmpty(buffer, "kind") {
			return "stop_buffer.kind"
		}
		if givenEmpty(buffer, "value") {
			return "stop_buffer.value"
		}
	}
	return ""
}

// Decode here so malformed inputs and domain validation share the same closed
// tool error contract. The SDK's typed adapter reports schema errors itself.
// readTool is the read tool that shows what a write saved; it is read only when
// readOnly is false, and "" there means no read tool shows the row.
func criterionTool[In, Out any](name, description string, readOnly bool, readTool string, call func(context.Context, In) (Out, error), emptyFields ...func([]byte) string) tool {
	note := ""
	if !readOnly {
		note = writeNote(readTool)
	}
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
				return criterionToolError(predictions.CriterionInvalidArgument, ""), nil
			}
			for _, emptyField := range emptyFields {
				if field := emptyField(raw); field != "" {
					return criterionEmptyError(field), nil
				}
			}
			var in In
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&in); err != nil {
				var code predictions.CriterionError
				if !errors.As(err, &code) {
					code = predictions.CriterionInvalidArgument
				}
				return criterionToolError(code, ""), nil
			}
			out, err := call(ctx, in)
			if err != nil {
				return criterionToolError(err, note), nil
			}
			encoded, err := json.Marshal(out)
			if err != nil {
				return criterionToolError(err, note), nil
			}
			return &gmcp.CallToolResult{
				StructuredContent: out,
				Content:           []gmcp.Content{&gmcp.TextContent{Text: string(encoded)}},
			}, nil
		})
	}}
}

func criterionEmptyError(field string) *gmcp.CallToolResult {
	code := string(predictions.CriterionInvalidArgument)
	return &gmcp.CallToolResult{
		IsError:           true,
		StructuredContent: map[string]string{"code": code, "field": field},
		Content:           []gmcp.Content{&gmcp.TextContent{Text: toolErr(code, field+" is given but empty; omit it for the default").Error()}},
	}
}

// criterionToolError answers a store failure with its code. note, when set, is
// the writing tool's sentence after store_unavailable (see writeNote); the code
// in the structured content stays bare.
func criterionToolError(err error, note string) *gmcp.CallToolResult {
	code := predictions.CriterionStoreUnavailable
	errors.As(err, &code)
	text := code.Error()
	if code == predictions.CriterionStoreUnavailable && note != "" {
		text = toolErr(text, note).Error()
	}
	return &gmcp.CallToolResult{
		IsError:           true,
		StructuredContent: map[string]string{"code": code.Error()},
		Content:           []gmcp.Content{&gmcp.TextContent{Text: text}},
	}
}
