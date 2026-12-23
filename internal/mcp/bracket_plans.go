package mcp

import (
	"context"
	"errors"
	"time"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/bracketplans"
)

type BracketPlanStore interface {
	SaveBracketPlan(context.Context, string, int, bracketplans.Terms, string) (bracketplans.Review, error)
	ApproveBracketPlan(context.Context, string, int, string, string, string) (bracketplans.Approval, error)
	CancelBracketPlan(context.Context, string, string) error
	ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error)
}

type bracketPlanCreateIn struct {
	bracketplans.Terms
	ID      string `json:"plan_id" jsonschema:"새 계획에 생성한 UUID 또는 수정할 기존 계획 ID. 같은 생성 요청을 재시도할 때는 같은 UUID를 사용하세요."`
	Version int    `json:"plan_version,omitempty" jsonschema:"수정할 계획의 현재 버전. 새 계획이면 생략합니다."`
}

type bracketPlanIDIn struct {
	ID string `json:"plan_id"`
}

type bracketPlanApproveIn struct {
	bracketPlanIDIn
	Version int    `json:"plan_version"`
	SHA256  string `json:"plan_sha256"`
}

type bracketPlanListIn struct {
	Account string `json:"account,omitempty"`
}

type bracketPlanListOut struct {
	Plans []bracketplans.Plan `json:"plans"`
}

func bracketPlanTools(store BracketPlanStore) []tool {
	return []tool{
		{"bracket_plan_create", func(s *gmcp.Server, _ Retro) {
			addBracketPlanTool(s, "bracket_plan_create",
				"브래킷 계획 초안을 저장합니다. 새 계획의 plan_id는 UUID이며, 같은 생성 요청의 재시도에는 같은 UUID를 사용하세요. 수정할 때는 현재 plan_version을 함께 넣으세요. 반환된 canonical_plan 전체를 운영자에게 보여 주세요. 저장은 승인을 포함하지 않습니다.",
				false, func(ctx context.Context, in bracketPlanCreateIn, actor string) (bracketplans.Review, error) {
					return store.SaveBracketPlan(ctx, in.ID, in.Version, in.Terms, actor)
				})
		}},
		{"bracket_plan_approve", func(s *gmcp.Server, _ Retro) {
			addBracketPlanTool(s, "bracket_plan_approve",
				"운영자가 canonical_plan을 확인하고 이 주문을 명시적으로 승인한 뒤에만 호출하세요. 해당 plan_id, plan_version, plan_sha256을 그대로 전달하세요.",
				false, func(ctx context.Context, in bracketPlanApproveIn, actor string) (bracketplans.Approval, error) {
					return store.ApproveBracketPlan(ctx, in.ID, in.Version, in.SHA256, actor, "pickle")
				})
		}},
		{"bracket_plan_cancel", func(s *gmcp.Server, _ Retro) {
			addBracketPlanTool(s, "bracket_plan_cancel", "브래킷 계획을 취소합니다.",
				false, func(ctx context.Context, in bracketPlanIDIn, actor string) (struct{}, error) {
					return struct{}{}, store.CancelBracketPlan(ctx, in.ID, actor)
				})
		}},
		{"bracket_plan_list", func(s *gmcp.Server, _ Retro) {
			addBracketPlanTool(s, "bracket_plan_list", "각 브래킷 계획의 최신 버전과 상태를 조회합니다.",
				true, func(ctx context.Context, in bracketPlanListIn, _ string) (bracketPlanListOut, error) {
					if in.Account != "" && !bracketplans.ValidAccount(in.Account) {
						return bracketPlanListOut{}, bracketplans.ErrInvalid
					}
					plans, err := store.ListBracketPlans(ctx, in.Account, time.Now().UTC())
					if plans == nil {
						plans = []bracketplans.Plan{}
					}
					return bracketPlanListOut{Plans: plans}, err
				})
		}},
	}
}

func addBracketPlanTool[In, Out any](s *gmcp.Server, name, description string, readOnly bool, run func(context.Context, In, string) (Out, error)) {
	closed := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: name, Description: description,
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: readOnly, OpenWorldHint: &closed},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in In) (*gmcp.CallToolResult, Out, error) {
		var zero Out
		id, ok := auth.IdentityFrom(ctx)
		email := auth.PrincipalKey(id.Email)
		if !ok || email == "" || id.Service != "" || id.QuizWriter != "" {
			return nil, zero, errors.New("운영자 인증이 필요합니다.")
		}
		out, err := run(ctx, in, "operator:"+email)
		switch {
		case err == nil:
			return nil, out, nil
		case errors.Is(err, bracketplans.ErrInvalid), errors.Is(err, bracketplans.ErrNotFound),
			errors.Is(err, bracketplans.ErrConflict), errors.Is(err, bracketplans.ErrInactive):
			return nil, zero, err
		case !readOnly:
			// Every writing tool of this family shows its plan in bracket_plan_list.
			return nil, zero, errors.New("브래킷 계획 요청을 처리하지 못했습니다. 쓰기가 저장됐을 수 있습니다. 재시도 전에 bracket_plan_list로 확인하세요.")
		default:
			return nil, zero, errors.New("브래킷 계획 요청을 처리하지 못했습니다.")
		}
	})
}
