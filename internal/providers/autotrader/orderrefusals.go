package autotrader

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// OrderRefusal is a refused or failed call of the order APIs, carried by a
// code from OrderRefusalCodes. AT's prose is never copied into it: Detail and
// Remedies hold only AT's identifier-shaped sub-reason and known remedy codes.
type OrderRefusal struct {
	Code        string
	Status      int
	Detail      string
	Remedies    []string
	RungResults []ApprovalRungResult
}

func (e *OrderRefusal) Error() string { return "order api refused: " + e.Code }

// atOrderCodes are the refusal codes of the order routes at auto_trader@df84a9f,
// each with its operator-facing reason.
var atOrderCodes = map[string]string{
	// app/routers/order_approvals_board.py
	"proposal_not_found":          "승인 대상 제안을 찾을 수 없습니다. 보드는 신규 주문(place) 제안만 다룹니다.",
	"confirmation_token_required": "손실 매도 2차 확인에는 확인 토큰이 필요합니다.",
	"binding_missing":             "이 제안에는 게시된 승인 요청이 없습니다.",
	"nonce_used":                  "이 승인 요청은 이미 사용되었습니다. 상세 화면에서 현재 상태를 확인하세요.",
	"binding_stale":               "확인한 뒤에 승인 요청이 바뀌었습니다. 상세를 다시 읽고 확인하세요.",
	"board_action_unsupported":    "보드는 신규 주문(place) 제안만 처리합니다. 취소·정정은 처리하지 않습니다.",

	// order_proposals/telegram_callback.py handle_web_approval
	"invalid_web_approval_action":           "AT가 알 수 없는 승인 동작으로 거부했습니다.",
	"approval_actor_invalid":                "AT가 승인 주체를 확인하지 못했습니다.",
	"web_approval_in_progress":              "같은 승인 요청이 이미 처리 중입니다. 상세 화면에서 결과를 확인하세요.",
	"web_approval_dead_letter":              "승인 처리 중 AT 오류가 났습니다. 주문이 나갔는지 확인할 수 없으니 주문 내역을 확인하세요.",
	"internal_error":                        "AT 내부 오류로 처리 결과를 확인할 수 없습니다. 상세 화면과 주문 내역을 확인하세요.",
	"lease_held":                            "다른 처리가 이 제안을 잡고 있습니다. 잠시 뒤 상태를 확인하세요.",
	"approval_window_blocked":               "지금은 승인 가능한 시간이 아니어서 주문을 보내지 않았습니다.",
	"EXPIRED":                               "제안 유효기간이 지났습니다.",
	"INVALID_VALID_UNTIL":                   "제안의 유효기간 값이 잘못되었습니다.",
	"DEFER_SESSION_CLOSED":                  "지금은 주문 가능한 장 시간이 아닙니다.",
	"CALENDAR_UNKNOWN":                      "시장 거래 달력을 확인할 수 없습니다.",
	"NO_EXECUTABLE_WINDOW":                  "다음 주문 가능 시간 전에 제안이 만료됩니다.",
	"loss_cut_confirmation_dispatch_failed": "손실 매도 2차 확인 요청을 게시하지 못했습니다.",

	// order_proposals/dispatch_contract.py and service.py: the published binding
	"approval_nonce_missing":                     "제안에 승인 번호(nonce)가 없습니다.",
	"approval_dispatch_snapshot_missing":         "게시된 승인 요청의 기록이 없습니다.",
	"approval_callback_subject_mismatch":         "승인 요청의 대상이 일치하지 않습니다.",
	"approval_dispatch_pending":                  "승인 요청이 아직 게시 중입니다.",
	"approval_dispatch_sent_superseded":          "이 승인 요청은 새 요청으로 대체되었습니다.",
	"approval_dispatch_failed":                   "승인 요청 게시가 실패했습니다.",
	"approval_dispatch_partial_failed":           "승인 요청 게시가 일부 실패했습니다.",
	"approval_dispatch_failed_superseded":        "실패한 승인 요청이 새 요청으로 대체되었습니다.",
	"approval_dispatch_attempt_mismatch":         "승인 요청의 게시 시도가 현재 것과 다릅니다.",
	"nonce_mismatch":                             "승인 번호(nonce)가 현재 값과 다릅니다.",
	"nonce_replay":                               "이미 사용한 승인 번호(nonce)입니다.",
	"approval_membership_revision_mismatch":      "승인 대상 구성 버전이 바뀌었습니다.",
	"approval_membership_digest_mismatch":        "승인 대상 구성이 바뀌었습니다.",
	"approval_card_action_mismatch":              "지금 게시된 승인 요청에서는 허용되지 않는 동작입니다.",
	"approval_dispatch_state_invalid":            "승인 요청 상태가 올바르지 않습니다.",
	"approval_dispatch_card_kind_invalid":        "승인 요청 종류가 올바르지 않습니다.",
	"approval_dispatch_already_current":          "이미 게시된 승인 요청이 있습니다.",
	"approval_dispatch_already_pending":          "게시 중인 승인 요청이 있습니다.",
	"approval_dispatch_attempt_not_found":        "게시 시도 기록을 찾을 수 없습니다.",
	"approval_dispatch_attempt_already_finished": "게시 시도가 이미 끝났습니다.",
	"approval_dispatch_channel_mismatch":         "승인 채널이 일치하지 않습니다.",
	"approval_membership_revision_not_next":      "승인 대상 구성 버전이 순서에 맞지 않습니다.",
	"approval_membership_digest_invalid":         "승인 대상 구성 값이 잘못되었습니다.",
	"approval_channel_invalid":                   "승인 채널 값이 잘못되었습니다.",
	"proposal_dispatch_card_kind_invalid":        "제안의 승인 요청 종류가 잘못되었습니다.",
	"auto_veto_not_available":                    "자동 승인 거부(veto) 대상이 아닙니다.",
	"auto_veto_nonce_requires_vc":                "자동 승인 거부(veto) 전용 요청입니다.",
	"proposal_superseded_by":                     "새 제안으로 대체되었습니다.",
	"proposal_terminal":                          "이미 끝난 제안입니다.",

	// dispatch failure codes, reported for a request that was not published
	"telegram_allowlist_empty":         "Telegram 허용 대화가 없어 게시하지 못했습니다.",
	"telegram_dispatch_failed":         "Telegram 게시가 실패했습니다.",
	"telegram_transport_error":         "Telegram 전송이 실패했습니다.",
	"approval_card_dispatch_failed":    "승인 요청 게시가 실패했습니다.",
	"approval_card_edit_failed":        "승인 요청 갱신이 실패했습니다.",
	"approval_context_dispatch_failed": "승인 설명 게시가 실패했습니다.",
	"approval_dispatch_superseded":     "게시 중에 새 승인 요청으로 대체되었습니다.",
	"approval_edit_message_missing":    "갱신할 승인 메시지가 없습니다.",
	"approval_payload_empty":           "승인 내용이 비어 있습니다.",
	"approval_payload_too_long":        "승인 내용이 너무 깁니다.",
	"proposal_not_pending_approval":    "제안이 승인 대기 상태가 아닙니다.",

	// loss cut confirmation
	"loss_cut_confirmation_missing":                   "손실 매도 2차 확인 요청이 없습니다.",
	"loss_cut_confirmation_invalid":                   "손실 매도 확인 정보가 올바르지 않습니다.",
	"loss_cut_confirmation_expired":                   "손실 매도 2차 확인 시간이 지났습니다.",
	"loss_cut_confirmation_principal_mismatch":        "1차 확인한 운영자와 다른 운영자입니다.",
	"loss_cut_confirmation_token_invalid":             "손실 매도 확인 토큰이 올바르지 않습니다.",
	"loss_cut_confirmation_binding_mismatch":          "1차 확인 때의 주문 내용과 달라졌습니다.",
	"loss_cut_confirmation_requires_loss_cut":         "손실 매도 제안이 아닙니다.",
	"loss_cut_confirmation_actor_invalid":             "손실 매도 확인 주체를 확인하지 못했습니다.",
	"loss_cut_confirmation_has_no_eligible_rungs":     "확인할 수 있는 대기 단계가 없습니다.",
	"loss_cut_first_nonce_not_consumed":               "손실 매도 1차 확인이 끝나지 않았습니다.",
	"loss_cut_confirmation_retrospective_missing":     "손실 매도 근거 회고가 없습니다.",
	"loss_cut_confirmation_invalid_average_cost":      "평균 매입가를 확인할 수 없습니다.",
	"loss_cut_confirmation_position_scope_invalid":    "보유 수량 범위를 확인할 수 없습니다.",
	"loss_cut_confirmation_quantity_exceeds_sellable": "주문 수량이 매도 가능 수량을 넘습니다.",

	// app/services/mandate/vocabulary.py MandateRefusal and the proposal gates
	"mandate_budget_exceeded":         "위임 예산 한도를 넘습니다.",
	"mandate_sector_cap":              "위임 업종 한도를 넘습니다.",
	"mandate_open_loss_cut":           "처리 중인 손실 매도가 있어 위임 주문이 막혔습니다.",
	"mandate_tranche_below_one_share": "분할 금액이 1주보다 작습니다.",
	"mandate_symbol_not_allowed":      "위임 대상 종목이 아닙니다.",
	"mandate_parking_symbol":          "대기 자금(파킹) 종목은 위임 대상이 아닙니다.",
	"mandate_symbol_reserved":         "다른 위임이 이 종목을 선점하고 있습니다.",
	"mandate_binding_mismatch":        "위임 계획과 제안의 연결이 일치하지 않습니다.",
	"mandate_account_mismatch":        "위임 계좌와 주문 계좌가 다릅니다.",
	"mandate_terms_not_current":       "위임 조건이 최신 버전이 아닙니다.",
	"mandate_expired":                 "위임이 만료되었습니다.",
	"mandate_binding_broken":          "위임 연결이 깨졌습니다.",
	"mandate_request_stale":           "위임 요청이 오래되었습니다.",
	"mandate_approver_not_allowed":    "이 운영자는 위임 계획 주문을 승인할 수 없습니다.",
	"mandate_invalid_transition":      "허용되지 않는 위임 상태 전환입니다.",
	"mandate_invalid_fields":          "위임 입력 값이 잘못되었습니다.",
	"mandate_plan_not_active":         "위임 계획이 활성 상태가 아닙니다.",
	"mandate_tranche_duplicate":       "같은 분할 주문이 이미 있습니다.",
	"mandate_tranche_uncertain":       "이전 분할 주문의 결과가 불확실합니다.",
	"mandate_scope_unknown":           "위임 범위를 확인할 수 없습니다.",
	"mandate_unsupported":             "위임에서 지원하지 않는 주문 형태입니다.",
	"mandate_batch_open":              "처리 중인 위임 묶음이 있습니다.",
	"mandate_batch_expired":           "위임 묶음이 만료되었습니다.",
	"mandate_batch_answered":          "위임 묶음에 이미 답했습니다.",
	"mandate_card_superseded":         "위임 승인 요청이 대체되었습니다.",
	"mandate_nonce_mismatch":          "위임 승인 번호가 다릅니다.",
	"mandate_calendar_unknown":        "위임 확인에 필요한 거래 달력을 알 수 없습니다.",
	"mandate_unreadable":              "위임 근거를 읽을 수 없어 막혔습니다.",
	"mandate_fence_unavailable":       "위임 한도 확인을 끝내지 못해 주문을 보내지 않았습니다. 다시 시도할 수 있습니다.",
	"mandate_drawdown_frozen":         "손실 폭 제한으로 위임이 동결되었습니다.",
	"mandate_plan_amount_exceeded":    "위임 계획 금액을 넘습니다.",
	"mandate_thesis_not_broken":       "손실 매도에 필요한 투자 논리 훼손 근거가 없습니다.",
	"mandate_activation_missing":      "위임 활성화 기록이 없습니다.",
	"mandate_tranche_not_activated":   "이 분할은 아직 활성화되지 않았습니다.",
	"mandate_terms_missing":           "위임 조건이 없습니다.",
	"mandate_switch_off":              "위임 기능이 꺼져 있습니다.",
	"mandate_auto_dispatch_active":    "자동 발송 설정이 켜져 있어 위임 주문 승인이 막혔습니다.",
	"mandate_account_not_enabled":     "위임 제안이 허용되지 않은 계좌 유형입니다.",
	"mandate_ask_unavailable":         "매도 호가를 읽을 수 없습니다.",
	"mandate_price_unavailable":       "가격을 읽을 수 없습니다.",

	// app/services/order_requests/vocabulary.py REFUSAL_CODES
	"plan_not_found":                 "해당 플랜을 찾을 수 없습니다.",
	"plan_not_executable":            "이 플랜 행은 주문으로 만들 수 없는 형태입니다.",
	"plan_not_active":                "플랜이 실행(active) 상태가 아닙니다.",
	"plan_expired":                   "플랜 유효기간이 지났습니다.",
	"plan_superseded":                "같은 종목에 새 플랜 버전이 있습니다. 후보 상세에서 다시 고르세요.",
	"plan_order_incomplete":          "플랜에 주문에 필요한 값이 빠졌거나 맞지 않습니다.",
	"account_not_allowed_for_market": "이 플랜에는 쓸 수 없는 계좌입니다.",
	"plan_side_not_supported":        "이 계좌는 플랜의 매매 방향을 지원하지 않습니다.",
	"plan_mock_only":                 "모의 전용 플랜이라 실계좌 요청을 만들 수 없습니다.",
	"board_channel_disabled":         "AT에서 보드 승인 채널이 꺼져 있습니다.",
	"order_proposals_disabled":       "AT에서 주문 제안 기능이 꺼져 있습니다.",
	"proposal_refused":               "AT가 주문 제안 생성을 거부했습니다.",
	"mock_account_disabled":          "AT에서 이 모의 계좌를 쓸 수 없습니다.",
	"mock_preflight_refused":         "모의 주문 사전 확인에서 거부되었습니다.",
	"mock_account_busy":              "모의 계좌가 다른 처리 중입니다. 잠시 뒤 다시 시도하세요.",
	"request_id_conflict":            "같은 요청 ID가 다른 플랜·계좌에 이미 사용되었습니다.",
}

// boardOrderCodes are the gate refusals of app/middleware/auth.py, which carry
// prose that is mapped here, and the failures the board raises itself.
var boardOrderCodes = map[string]string{
	"at_disabled":                "AT에서 꺼져 있음",
	"gate_not_configured":        "AT의 보드 주문 승인 설정(전용 토큰·허용 운영자)이 갖춰지지 않았습니다.",
	"token_rejected":             "AT가 보드의 주문 승인 토큰을 거부했습니다.",
	"operator_not_allowed":       "AT의 주문 승인 허용 목록에 없는 운영자입니다.",
	"level_token_not_configured": "AT에 레벨 플랜 읽기 토큰 설정이 없습니다.",
	"level_token_rejected":       "AT가 보드의 레벨 플랜 읽기 토큰을 거부했습니다.",
	"upstream_unavailable":       "AT에 연결할 수 없거나 알 수 없는 응답을 받았습니다.",
	"timeout":                    "AT 응답 시간이 초과되었습니다.",
	"schema_mismatch":            "AT 응답 형식을 해석할 수 없습니다.",
	"validation_error":           "요청 형식이 거부되었습니다.",
}

// OrderRefusalCodes is the closed set of codes the order pages show, each with
// its Korean reason. Any other code is shown as upstream_unavailable.
var OrderRefusalCodes = func() map[string]string {
	all := make(map[string]string, len(atOrderCodes)+len(boardOrderCodes))
	for _, set := range []map[string]string{atOrderCodes, boardOrderCodes} {
		for code, reason := range set {
			all[code] = reason
		}
	}
	return all
}()

// OrderRemedies are what the operator can do about a plan_mock_only refusal.
var OrderRemedies = map[string]string{
	"watchlist_add_enables_live_next_plan":      "운영자 watchlist에 종목을 넣으면 다음 플랜 생성부터 실계좌 대상이 됩니다.",
	"us_plan_strategy_must_be_live_in_registry": "미국 정규장 플랜은 해당 플랜 전략이 전략 레지스트리에서 live여야 합니다.",
}

// atGateRefusals are the prose refusals the AT middleware answers before a
// route runs.
var atGateRefusals = map[int]map[string]string{
	http.StatusNotFound: {"Not Found": "at_disabled", "proposal_not_found": "proposal_not_found"},
	http.StatusUnauthorized: {
		"Invalid order approval token": "token_rejected",
		"Invalid level plans token":    "level_token_rejected",
	},
	http.StatusForbidden: {
		"Order approval board not configured":     "gate_not_configured",
		"Operator not allowed":                    "operator_not_allowed",
		"Level plans token not configured":        "level_token_not_configured",
		"Level plans token header not configured": "level_token_not_configured",
	},
}

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_.:,=-]{1,128}$`)

// identifier returns value when it is shaped like a code or an id, else "".
func identifier(value string) string {
	if identifierPattern.MatchString(value) {
		return value
	}
	return ""
}

// windowCodes are AT's ApprovalWindowCode refusals.
var windowCodes = map[string]bool{
	"EXPIRED": true, "INVALID_VALID_UNTIL": true, "DEFER_SESSION_CLOSED": true,
	"CALENDAR_UNKNOWN": true, "NO_EXECUTABLE_WINDOW": true,
}

// classifyOrderCode maps one AT reason string to a closed code and its
// identifier-shaped sub-reason. Some AT reasons carry a value after a colon.
func classifyOrderCode(raw string) (code, detail string) {
	if _, ok := atOrderCodes[raw]; ok {
		return raw, ""
	}
	for _, prefix := range []string{"proposal_superseded_by", "proposal_terminal"} {
		if rest, ok := strings.CutPrefix(raw, prefix+":"); ok {
			return prefix, identifier(rest)
		}
	}
	if rest, ok := strings.CutPrefix(raw, "approval_window:"); ok {
		window, extra, _ := strings.Cut(rest, ":")
		if windowCodes[window] {
			return window, identifier(extra)
		}
		return "approval_window_blocked", identifier(rest)
	}
	return "upstream_unavailable", ""
}

// atRefusal builds a refusal from AT's {error, reason?, remedies?} object.
func atRefusal(status int, code, reason string, remedies []string) *OrderRefusal {
	closed, detail := classifyOrderCode(code)
	refusal := &OrderRefusal{Code: closed, Status: status, Detail: detail}
	if closed == "upstream_unavailable" {
		return refusal
	}
	if sub := identifier(reason); sub != "" {
		refusal.Detail = sub
	}
	for _, remedy := range remedies {
		if _, ok := OrderRemedies[remedy]; ok {
			refusal.Remedies = append(refusal.Remedies, remedy)
		}
	}
	return refusal
}

// parseOrderRefusal reads a non-200 answer. AT sends {"detail": "<prose or
// code>"} or {"detail": {"error": "<code>", ...}}; FastAPI's own validation
// errors send a list.
func parseOrderRefusal(status int, body []byte) *OrderRefusal {
	var envelope struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &envelope) == nil && len(envelope.Detail) > 0 {
		var text string
		if json.Unmarshal(envelope.Detail, &text) == nil {
			if code := atGateRefusals[status][text]; code != "" {
				return &OrderRefusal{Code: code, Status: status}
			}
		} else {
			var object previewRefusal
			if json.Unmarshal(envelope.Detail, &object) == nil && object.Error != "" {
				return atRefusal(status, object.Error, object.Reason, object.Remedies)
			}
			if status == http.StatusUnprocessableEntity {
				return &OrderRefusal{Code: "validation_error", Status: status}
			}
		}
	}
	return &OrderRefusal{Code: "upstream_unavailable", Status: status}
}
