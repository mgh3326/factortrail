# 구역 규칙 기록 (`factortrail zone-record`)

규칙 `zone-fvg-1h-long-v1`이 새 봉에서 찾은 구역을 한 번 저장하고, 각 구역의 최종 결과를 한 번 저장합니다. 주문은 내지 않고, 연습·일지·예측·퀴즈 테이블은 건드리지 않습니다.

- 종목: BTCUSDT, ETHUSDT, SOLUSDT, XRPUSDT, BNBUSDT, DOGEUSDT (바이낸스 현물)
- 시작 경계: `2026-12-23T05:03:00Z` 뒤에 확정된 구역만 저장합니다. 바꾸는 플래그는 없습니다.
- 기준 시각(`as_of`): 마지막으로 마감한 정시입니다. 그 뒤의 분봉은 쓰지 않습니다.

## 한 번 하는 준비

1. 스키마 소유 역할의 DSN으로 `factortrail migrate`를 실행해 `0039_zone_rule_records`를 적용합니다.
2. `serve` 역할에 권한을 줍니다. 시퀀스·UPDATE·DELETE 권한은 필요 없습니다.

```sql
GRANT SELECT, INSERT ON factortrail.zone_rule_scans, factortrail.zone_rule_candidates,
  factortrail.zone_rule_outcomes TO ft_serve;
```

되돌리기는 `factortrail migrate --down 0039_zone_rule_records`입니다. 행이 하나라도 있으면 거부합니다.

## 실행

`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`에 `serve` 역할의 URL을 둡니다. DSN은 플래그로 받지 않습니다.

```sh
factortrail zone-record            # 기록합니다
factortrail zone-record --dry-run  # 읽고 계산만 합니다. 아무것도 쓰지 않습니다
```

바깥 스케줄러가 매시 정각에서 몇 분 지난 때에 한 번 실행합니다. 이 명령은 스케줄을 등록하지 않습니다.

표준 출력은 JSON 한 줄입니다. 아래는 가짜 자료의 예이고, 종목 두 개만 남겼습니다.

```json
{"rule":"zone-fvg-1h-long-v1","as_of":"2026-12-25T06:00:00Z","dry_run":false,"symbols":[{"symbol":"BTCUSDT","new_candidates":1,"new_outcomes":{"closed":1,"unfilled":0,"gap_minutes":0},"unresolved":0,"open":[]},{"symbol":"ETHUSDT","new_candidates":0,"new_outcomes":{"closed":0,"unfilled":0,"gap_minutes":0},"unresolved":0,"open":[]}]}
```

- `new_candidates`, `new_outcomes`: 이번에 새로 저장한 수입니다(`--dry-run`이면 저장했을 수).
- `unresolved`: 아직 결과가 없는 후보 수입니다.
- `open`: 아직 결과가 없는 구역 목록입니다. 아래 "열린 구역"을 봅니다.
- 결과 상태: `closed`(체결 뒤 청산), `unfilled`(체결 없이 48시간이 지남), `gap_minutes`(분봉이 빠져 판정하지 못함).

## 열린 구역 (`open`)

종목마다 항상 배열이며, `formed_open`이 이른 것부터입니다. `unresolved`에 든 구역 중 `as_of`까지 확정된 것을 모두 담습니다(저장해 둔 것과 이번에 찾은 것). 다른 호스트의 앞선 시계가 저장해 `as_of` 뒤에 확정된 구역은 `unresolved`에만 세고 담지 않습니다. 실패하거나 건너뛴 종목은 빈 배열입니다. `--dry-run`도 같은 목록을 냅니다.

| 필드 | 뜻 |
|---|---|
| `formed_open` | 구역을 만든 1시간봉의 시작 |
| `confirmed_at` | 확정 시각 |
| `expires_at` | 확정 시각 + 48시간 |
| `top`, `mid`, `bottom` | 매수 단 세 가격 |
| `stop` | 손절가 |
| `average`, `risk` | 세 단이 모두 체결될 때의 평균가와, 평균가에서 손절가까지의 거리 |
| `stop_percent` | `risk`가 `average`의 몇 %인지(소수 12자리) |
| `t1` | `as_of` 시점의 1차 목표가. 닿기 전까지는 새 고점을 따라 오르고, 닿은 뒤에는 닿기 전 봉까지의 값에 머뭅니다. |
| `reward` | (`t1` − `average`) ÷ `risk`(소수 12자리) |
| `eligible` | 두 조건(손절 거리, 손익비)을 채우고 `t1`이 `top`보다 높은지 |
| `reason` | 자격이 없는 이유: `stop_too_small`, `target_not_above_zone`, `reward_too_small`. 자격이 있으면 필드가 없습니다. |
| `state` | `waiting`(어느 단도 체결한 분봉 없음), `open`(체결했고 아직 청산 전), `gap_minutes`(분봉이 빠져 수명이 끝날 때까지 알 수 없음) |
| `touch_open` | 구역에 닿은 마감 1시간봉의 시작. `open`에서 시간봉에 터치가 없거나 첫 체결보다 뒤에 나타나면 첫 체결이 속한 시간의 시작을 표시합니다. 그 밖에 터치가 없으면 필드를 생략합니다. |

이렇게 분봉의 첫 체결 시각을 사용하는 `open` 항목의 `t1`, `reward`, `eligible`은 확정 시각부터 첫 체결 시간 직전까지의 시간봉으로 계산합니다. 보고서는 체결 전에 알 수 있던 목표가를 보여 주고, 나중에 저장되는 결과는 매시간 실행했을 때 기록했을 목표가를 사용합니다. 따라서 보고서의 `t1`이 저장되는 결과의 `t1`보다 낮을 수 있습니다.

시각은 UTC RFC 3339이고, 가격은 저장하는 후보·결과와 같은 문자열입니다. 아래는 가짜 숫자의 항목 하나입니다.

```json
{"formed_open":"2026-12-23T05:00:00Z","confirmed_at":"2026-12-23T06:00:00Z","expires_at":"2026-12-25T06:00:00Z","top":"105","mid":"103","bottom":"101","stop":"100.45","average":"102.5","risk":"2.05","stop_percent":"2.000000000000","t1":"107","reward":"2.195121951220","eligible":true,"state":"waiting"}
```

읽는 쪽이 지킬 것:

1. 값은 `as_of`까지의 마감한 시간봉만으로 계산한 것입니다. 진행 중인 시간에 대한 약속이 아닙니다.
2. `state`가 `waiting`이 아니거나 `touch_open`이 있는 구역에는 진입하지 않습니다.
3. `as_of`를 읽고 값이 얼마나 오래됐는지 판단합니다.

## 종료 코드

| 코드 | 뜻 |
|---|---|
| 0 | 모든 종목을 처리했습니다. `"skipped":"locked"`인 종목이 있어도 0입니다(다른 프로세스가 그 종목을 처리 중). |
| 1 | 종목이나 DB가 하나 이상 실패했습니다. JSON의 `error`와 표준 오류의 한 줄을 봅니다. |
| 2 | 사용법이나 설정이 잘못됐습니다. 아무것도 읽지 않습니다. |

실패한 종목은 이번 실행에서 아무것도 쓰지 않고, 다른 종목은 계속합니다. 다음에 성공한 실행이 빠진 구간을 채웁니다.

| `error` | 뜻과 할 일 |
|---|---|
| `read` | 거래소 읽기가 실패했습니다. 다음 실행을 기다립니다. |
| `last_hour_missing` | 마지막 마감 시간봉이 아직 없습니다. 다음 실행을 기다립니다. |
| `rate_limited` | 거래소가 429 또는 418로 답했습니다. 실행을 바로 끝내고, 남은 종목은 `"skipped":"rate_limited"`입니다. 곧바로 다시 실행하지 않습니다. |
| `database` | DB 읽기나 쓰기가 실패했습니다. 접속, 마이그레이션 `0039`, 위의 GRANT를 확인합니다. |
| `bad_data` | 봉이나 저장한 구역을 규칙이 거부했습니다. 반복되면 버그로 올립니다. |
| `canceled` | 실행이 중간에 중단됐습니다. |

## 늦게 실행하면

- 두 번 실행해도, 늦게 실행해도, 며칠 멈췄다 실행해도 같은 후보와 결과를 저장합니다. 다른 것은 `first_seen_at`, `backfilled`, `recorded_at`뿐입니다.
- `backfilled`는 구역 확정 뒤 2시간이 넘어서 처음 본 후보입니다.
- 오래 멈췄으면 봉을 500개씩 나눠 읽고, 요청 사이에 250ms를 쉽니다. 그만큼 실행이 길어집니다.
- 구역의 48시간 수명 안에 분봉이 빠져 있으면 수명이 끝날 때까지 결과를 쓰지 않습니다. 끝난 뒤에도 빠져 있으면 `gap_minutes`를 저장하고, 저장한 결과는 고치지 않습니다.
- 예외 하나: 거래소가 수명이 끝난 **뒤에** 빠진 분봉을 채우면, 그 뒤에 처음 판정하는 실행은 정상 결과를 저장합니다. 매시간 실행했다면 이미 `gap_minutes`가 저장돼 있습니다.

## 마지막 스캔 읽기

`zone_rule_scans`의 행은 그 종목의 그 시각까지 봤다는 증거입니다. 구역이 없어도 한 행이 생깁니다.

```sql
SELECT symbol, max(hours_through) AS hours_through, max(recorded_at) AS recorded_at
FROM factortrail.zone_rule_scans
WHERE rule = 'zone-fvg-1h-long-v1'
GROUP BY symbol
ORDER BY symbol;
```

`hours_through`가 `08:00`이면 07:00~08:00 봉까지 봤다는 뜻입니다. 정상이면 여섯 종목 모두 가장 최근 정시입니다. 뒤처진 종목은 `--dry-run` 출력의 `error`로 원인을 확인합니다.

## 보드에서 읽기 (`/zone-record`)

예측 저장소(`FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`)가 설정된 보드에만 메뉴 "규칙 기록"과 두 페이지가 있습니다. 읽기만 하며, `serve` 역할의 `SELECT` 권한으로 됩니다.

- `/zone-record`: 50번 판정의 진행, 종목별 마지막으로 본 시각, 구역 목록(최신 형성 순, 50건씩, 구분별 필터).
- `/zone-record/{symbol}/{formed}`: 구역 하나. `formed`는 만든 1시간봉의 시작(UTC, 예: `20261223T060000Z`)입니다.

구분은 다섯 가지입니다. **대기**(결과 없음), **미체결**, **자료 빠짐**, **자격 미달**(청산했지만 두 조건 중 하나 이상을 못 채움), **판정 대상**(청산했고 조건을 채움). 판정 대상만 50건과 평균에 들어갑니다.

- 판정 표본은 구역에 닿은 시각, 그다음 종목 순으로 센 처음 50건입니다. 거래소에 시간봉이 빠져 저장된 닿은 시각이 없거나 첫 체결보다 늦으면, 첫 체결이 든 시간을 씁니다. 50건이 차고, 50번째 거래가 닿기 전(같은 시각 포함)에 확정된 구역이 모두 결과를 가진 뒤에 판정합니다. 그 전에는 "아직 판정 전"입니다.
- 95% 구간: 구역을 확정한 UTC 주(월요일 시작)를 복원 추출로 10,000번 다시 뽑고, 매번 순 R의 합을 거래 수로 나눈 값의 2.5%와 97.5% 분위수입니다. 난수 시드가 고정이라 같은 기록은 같은 구간을 냅니다. 주가 2개 미만이면 구간이 없습니다.
- 판정: 구간이 0보다 위면 "이익 쪽", 아래면 "손실 쪽", 그 밖에는 "아직 알 수 없음"입니다.
- "기록이 멈춤": 그 종목을 마지막으로 본 시각이 3시간보다 오래됐거나 한 번도 본 적이 없습니다. 위의 "마지막 스캔 읽기"와 실행 로그를 확인합니다.
- 뒤늦게 채운 구역은 저장되는 순간부터 구역에 닿은 시각 순서에 끼어듭니다. 그래서 기록이 멈췄던 종목이 있으면, 채우기 전에 본 판정은 달라질 수 있습니다.
- 기록이 5,000건을 넘으면 페이지는 일부만 세지 않고 503을 냅니다.
