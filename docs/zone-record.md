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
{"rule":"zone-fvg-1h-long-v1","as_of":"2026-12-25T06:00:00Z","dry_run":false,"symbols":[{"symbol":"BTCUSDT","new_candidates":1,"new_outcomes":{"closed":1,"unfilled":0,"gap_minutes":0},"unresolved":0},{"symbol":"ETHUSDT","new_candidates":0,"new_outcomes":{"closed":0,"unfilled":0,"gap_minutes":0},"unresolved":0}]}
```

- `new_candidates`, `new_outcomes`: 이번에 새로 저장한 수입니다(`--dry-run`이면 저장했을 수).
- `unresolved`: 아직 결과가 없는 후보 수입니다.
- 결과 상태: `closed`(체결 뒤 청산), `unfilled`(체결 없이 48시간이 지남), `gap_minutes`(분봉이 빠져 판정하지 못함).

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
