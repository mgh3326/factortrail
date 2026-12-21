# 브래킷 계획과 주문별 승인

Factortrail은 `factortrail` 스키마에 계획 버전, 승인, 취소·만료 이벤트를 추가 기록합니다. 실행 주체는 fillwire입니다. `factortrail migrate`로 저장소 스키마를 적용합니다. `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`으로 연결하는 기존 `ft_serve` 역할에는 다음 권한이 필요합니다.

```sql
GRANT SELECT, INSERT ON factortrail.bracket_plans, factortrail.bracket_plan_approvals,
    factortrail.bracket_plan_events TO ft_serve;
```

## Pickle에서 계획 확인과 승인

네 도구 모두 Cloudflare Access에서 확인한 운영자 이메일이 필요합니다. 기록에 남는 운영자 식별자는 `operator:<email>`입니다.

| 도구 | 입력과 결과 |
| --- | --- |
| `bracket_plan_create` | 아래 주문 조건과 요청자가 생성한 UUID 형식의 `plan_id`를 저장하고 `plan_id`, `version`, `plan_sha256`, `canonical_plan`을 돌려줍니다. 계획을 수정하려면 바뀐 주문 조건 전체에 기존 `plan_id`와 현재 `plan_version`을 추가합니다. 같은 생성 요청을 재시도할 때는 같은 `plan_id`와 주문 조건을 보내면 최초 응답을 다시 받습니다. 수정으로 생긴 새 버전은 항상 초안입니다. |
| `bracket_plan_approve` | 운영자가 `canonical_plan` 전체를 보고 이 주문을 명시적으로 승인하면 반환받은 `plan_id`와 `plan_sha256`, 그리고 반환된 `version`을 `plan_version`으로 넣어 별도 호출합니다. 현재 버전과 해시가 모두 일치해야 `pickle` 채널 승인이 기록됩니다. |
| `bracket_plan_cancel` | `plan_id`에 취소 이벤트를 기록합니다. |
| `bracket_plan_list` | 각 계획의 최신 버전, 상태와 승인을 반환합니다. `account`를 주면 해당 계좌만 조회합니다. |

주문 조건 예시

```json
{
  "account": "kis_mock",
  "market": "kr",
  "venue": "KRX",
  "symbol": "005930",
  "side": "buy",
  "quantity": "2",
  "entry": {"type": "limit", "price": "100.00", "trigger": "ask_at_or_below"},
  "stop_price": "99.50",
  "target_price": "101.00",
  "valid_until": "2027-01-04T06:00:00Z"
}
```

계좌는 `kis_mock`, `kis_live`, `toss_live`, `upbit_live`, `binance_spot_live` 중 하나입니다. `market`은 `kr`, `us`, `crypto` 중 하나입니다. 한국 종목은 6자리 코드, 미국 종목 클래스는 점 표기(예시 `BRK.B`), 업비트는 `KRW-XXX` 형식을 사용합니다. KR·US 수량은 정수 값이어야 합니다. 가격과 수량은 십진 문자열이며 `target_price > entry.price > stop_price > 0`이어야 합니다. `valid_until`은 미래의 RFC3339 시각입니다. `entry.trigger`가 `none`이면 장이 열릴 때 진입하는 조건입니다.

계획 생성과 수정은 승인 없이 완료됩니다. 실계좌 계획을 조회 API에서 제공하려면 최신 버전에 대한 별도 승인이 필요합니다. `kis_mock` 초안은 승인 없이도 조회 대상입니다. fillwire v1의 실행 계좌는 `kis_mock`입니다. 실계좌 개통 전에 Pickle 승인의 운영자 확인을 별도로 적용합니다(hk 9570).

## 보드에서 계획 만들기와 승인

보드의 `/bracket-plans` 화면은 Cloudflare Access로 확인한 운영자만 볼 수 있습니다. 다른 요청에는 `404`를 반환합니다. 같은 저장소를 쓰므로 추가 권한은 필요하지 않습니다.

- `/bracket-plans/new`에서 계획을 저장합니다. 입력 칸마다 검증 메시지를 보여 주며, 유효기간은 KST로 입력하고 UTC로 저장합니다. 저장 폼의 `plan_id`는 한 폼 안에서 고정되므로 같은 값을 다시 보내면 같은 계획으로 처리됩니다.
- `/bracket-plans/{id}`에서 `canonical_plan` 전체와 해시를 보여 줍니다. `이 버전 승인 (보드)` 버튼은 화면에 보인 `plan_version`과 `plan_sha256`을 그대로 보내며, 최신 버전이나 해시가 다르면 `409`로 거부합니다. 기록 채널은 `board`입니다.
- `계획 취소`는 취소 이벤트를 기록합니다. 취소되었거나 만료된 계획은 승인할 수 없습니다.
- 실행 상태 열은 fillwire 실행 기록을 읽는 경로(hk 9560)가 연결되기 전까지 `아직 연결되지 않음`으로 표시합니다.

## fillwire 조회 API

```http
GET /api/bracket-plans?state=approved&account=kis_mock
X-Bracket-Plans-Token: <token>
```

`BRACKET_PLANS_API_ENABLED=true`로 켭니다. 끄면 저장소에 접근하기 전에 `404`를 반환합니다. 서버의 `BRACKET_PLANS_TOKEN`이 비어 있으면 `403`, 헤더가 없거나 값이 다르면 `401`입니다. Cloudflare Access 세션 쿠키는 이 인증에 사용되지 않습니다. `state=approved`와 유효한 `account`를 각각 한 번 지정해야 합니다. 조회할 수 없으면 `503`을 반환합니다.

`limit`과 `cursor`를 모두 생략하면 기존 형식인 `schema_version: "bracket-plan/v1"`, UTC RFC3339 `read_at`, 전체 `plans` 배열을 반환합니다. 기존 클라이언트가 이 세 필드를 그대로 읽을 수 있습니다.

페이지 조회는 `limit` 또는 `cursor`를 쿼리에 명시해 선택합니다. 첫 요청은 `&limit=200`을 추가합니다. `limit`을 생략한 후속 요청의 기본값은 200이며 최대값은 500입니다. 이 형식에는 `next_cursor`가 추가됩니다. 계획은 `plan_id` 오름차순이며, 같은 `state`와 `account`에 이전 `next_cursor` 값을 `cursor`로 전달해 마지막 페이지(`next_cursor: null`)까지 읽습니다. 이전 형식의 전체 응답에는 페이지 크기 제한이 없으므로 새 소비자는 페이지 조회를 사용합니다.

각 계획에는 위 주문 조건과 `plan_id`, `version`, `created_at`, `created_by`, `state`, `approval`이 들어 있습니다. 승인 객체는 `approval_id`, `approved_by`, `approved_at`, `channel`, `plan_version`, `plan_sha256`을 포함합니다. `kis_mock`의 미승인 계획은 `state: "draft"`, `approval: null`로 반환합니다. 취소·만료된 계획은 배열에서 제외합니다. 만료는 이벤트 기록 여부와 관계없이 `valid_until`을 기준으로 적용합니다.

### 승인 해시

`canonical_plan`은 승인이 기록될 때의 계획을 미리 보여주는 JSON 문자열입니다. 이 문자열의 `state` 값은 `approved`이며 조회 API가 돌려주는 승인된 계획과 일치합니다. `approval` 키를 제외하고 RFC 8785(JSON Canonicalization Scheme)로 직렬화합니다. 십진 문자열은 입력 표기를 유지합니다. 시각은 UTC `Z` 형식이며, 마이크로초 단위로 저장하고 뒤쪽 소수점 0을 생략합니다. 마지막 개행 없이 이 바이트열에 SHA-256을 적용해 소문자 16진수로 표현합니다. fillwire는 승인된 계획의 `version`과 `approval.plan_version`을 대조하고 동일한 방식으로 해시를 계산합니다.
