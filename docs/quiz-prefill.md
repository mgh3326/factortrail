# 퀴즈 차트 과거 봉 채우기

`factortrail quiz-prefill`은 퀴즈 목록의 문항을 읽고, 각 차트의 첫 조회에
필요한 과거 봉을 fillwire에 채워 달라고 요청합니다. 공개 초점에 필요한 이력도
포함합니다. 공개된 문항은 근거가 가리키는 과거 봉과 문제 시점 뒤에 표시할 봉까지
포함합니다. 12h 차트는 4h 봉을 만드는 분봉을 채웁니다.

Binance와 Upbit(KRW 마켓)의 1h·4h·12h 문항은 채울 것이 없어 창을 만들지 않습니다.
퀴즈 차트가 이 봉을 chart API에서 `1h`·`4h`로 바로 받고, fillwire는 그 봉을 저장하지
않기 때문입니다. 이런 문항은 `no_fill_questions`에 셉니다. 15m·1d 문항은 그대로
채웁니다.

같은 종목과 간격의 겹치는 범위를 합친 뒤 UTC 기준으로 나눕니다. 분봉 창은 하루,
일봉 창은 최대 1,000일입니다. 종목 이름 순으로 진행하고 각 종목과 간격의 최신
창부터 읽습니다. 이미 저장된 창은 건너뛰고, 저장 모드가 `write`인 창만 채웁니다.
재실행하면 아직 빠진 봉이 있는 창에만 채움을 요청합니다.

## 실행 전 확인

fillwire가 `fill=none`을 추가한 PR mgh3326/fillwire#225를 포함해야 합니다. 그 전의
chart API는 `fill`을 모르는 항목으로 보고 HTTP 400으로 거절하므로, `--dry-run`과 일반
실행이 모두 실패합니다. 두 방식 중 어느 것이든 실행하기 전에 fillwire를 먼저 올립니다.
보드의 봉 조회는 이전 버전에서도 되기 때문에 보드만 보고는 알 수 없습니다(Binance·Upbit
1h·4h는 아래처럼 예외입니다).

Binance의 1h·4h 봉을 바로 받는 factortrail 버전은 fillwire PR mgh3326/fillwire#241(hk 10378)이
들어간 chart API가 필요합니다. 그 전의 chart API는 1h·4h를 분봉 예산(1h 24봉, 4h 6봉)
안에서만 답하고 더 긴 범위는 HTTP 400으로 거절하므로, Binance 1h·4h·12h 퀴즈 차트를 읽지
못하고 `chart_bars_until`도 실패합니다. 1m으로 되돌아가는 우회는 없습니다. 따라서 이
factortrail 버전을 올리기 전에 #241이 들어간 chart API를 먼저 배포하고 아래 요청이
200인지 확인합니다(`fill`은 붙이지 않고, `from`은 30봉 이상 지난 시각).

```
GET /v1/bars?market=crypto&venue=binance&symbol=BTCUSDT&interval=4h&from=...&to=...
```

fillwire를 #241 이전으로 되돌릴 때는 factortrail도 함께 되돌립니다.

Upbit의 1h·4h 봉을 바로 받는 factortrail 버전(hk 10410)은 fillwire PR
mgh3326/fillwire#242(hk 10409)가 들어간 chart API가 필요합니다. 그 전의 chart API는
Upbit 1h·4h를 분봉 예산(1h 24봉, 4h 6봉) 안에서만 답하고 더 긴 범위는 HTTP 400으로
거절하므로, Upbit KRW 마켓의 1h·4h·12h 퀴즈 차트를 읽지 못하고 `chart_bars_until`도
실패합니다. 종목 차트는 저장된 봉으로 대신합니다. 여기에도 1m으로 되돌아가는 우회는
없습니다. 이 factortrail 버전을 올리기 전에 #242가 들어간 chart API를 먼저 배포하고
아래 요청이 200인지 확인합니다(`fill`은 붙이지 않고, `from`은 30봉 이상 지난 시각).

```
GET /v1/bars?market=crypto&venue=upbit&symbol=KRW-BTC&interval=4h&from=...&to=...
```

fillwire를 #242 이전으로 되돌릴 때는 factortrail도 함께 되돌립니다.

## 실행

`zone-record`와 같은 serve 역할의 `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`,
보드와 같은 `FACTORTRAIL_CHART_API_URL`과 `FACTORTRAIL_CHART_API_TOKEN`을 사용합니다.
명령은 퀴즈 DB를 읽기만 하며 봉 저장은 fillwire가 맡습니다.

```sh
factortrail quiz-prefill --dry-run
factortrail quiz-prefill
factortrail quiz-prefill --pause 10s --max-windows 50
factortrail quiz-prefill --max-windows 50 --resume 'UPBIT:BTCKRW/1m/2026-05-20T00:00:00Z'
```

`--dry-run`은 저장된 봉만 읽어 채움이 필요한 창을 셉니다. 일반 실행은 채움을
요청한 뒤 `--pause`만큼 기다려 저장 여부를 다시 확인합니다. 기본값은
`5s`이고 허용 범위는 `1s`부터 `60s`까지입니다. 실패하면 60초를 기다린 뒤 같은 창을
한 번 더 시도합니다. `--max-windows`의 기본값은 200이며 1부터 2,000까지 지정할 수
있습니다. 같은 창의 재시도는 한도에 중복으로 세지 않습니다.

## 이어서 실행하기

창의 순서는 고정되어 있습니다. 종목 이름 순, 같은 종목에서는 간격(`1d`, `1m`) 순,
그 안에서는 최신 창부터입니다. 실행이 중간에 멈추면 결과의 `next`에 이어서 할 창의
토큰(`종목/간격/창 시작 UTC`)이 담깁니다. 이 값을 `--resume`에 그대로 넘깁니다.

| `stopped` | `next`가 가리키는 창 |
| --- | --- |
| `max_windows` | 마지막으로 처리한 창의 다음 창 |
| `failures` | 연속 실패한 세 창 가운데 첫 창 |
| `cancelled` | 처리하던 창 |

- 끝까지 처리하면 `next`는 빈 문자열입니다. 마지막 창에서 한도에 닿아 `stopped`가
  `max_windows`여도 그렇습니다. 처음부터 다시 돌릴 때는 `--resume`을 빼며, 빈 값을
  넘기면 사용법 오류입니다.
- 창을 하나도 시작하지 못하고 끝나면(시작 전 취소, DB 조회 실패) `next`는 넘겨받은
  `--resume` 값 그대로입니다.
- 새 문항 때문에 토큰의 창이 계획에서 없어졌으면 순서상 그다음 창부터 진행합니다.
- `--resume`으로 지나친 창은 `skipped`에만 세고 조회하지 않습니다. 앞 실행에서 실패한
  창이 있으면 다음 결과에 다시 나오지 않으므로, `--resume` 없는 실행에서 다시 확인합니다.
- `--dry-run`에는 `--resume`을 쓸 수 없습니다.

## 결과 읽기

표준 출력에는 JSON 한 줄을, 표준 오류에는 진행 상황을 출력합니다.

| 항목 | 의미 |
| --- | --- |
| `dry_run` | 저장된 봉만 조회한 실행 여부 |
| `questions`, `skipped_questions` | 목록에서 읽은 문항 수와, 보관되었거나 차트를 지원하지 않아 건너뛴 문항 수 |
| `no_fill_questions` | 채울 봉이 없는 문항 수(Binance·Upbit KRW 1h·4h·12h). `skipped_questions`에는 넣지 않습니다 |
| `truncated` | 목록 조회 결과가 문항 조회 상한에 도달했는지 여부 |
| `stopped` | 전체 처리 시 빈 문자열, 채움 창 한도 도달 시 `max_windows`, 세 창 연속 실패 시 `failures`, 신호로 중단 시 `cancelled` |
| `next` | 멈춘 실행이 이어서 할 창의 토큰. 끝까지 처리했으면 빈 문자열 |
| `series` | `symbol`과 `interval`(`1m`, `1d`)별 집계 |

저장된 것으로 세는 봉은 `confirmed`와 `no_trade`뿐입니다. 확정 시각이 지난 `forming`은
빠진 봉입니다. 확정 시각은 fillwire의 `FinalAfterOpen`과 같이 1분봉은 시작 62초 뒤,
일봉은 다음 UTC 자정이며, 그 전의 봉은 있어도 없어도 집계에 넣지 않습니다.

각 집계에서 창 하나는 다음 중 하나입니다. 이 창 수를 합하면 `windows`입니다.

- `stored`: 이번 실행에서 채움을 요청하기 전에 이미 빠진 봉이 없던 창.
- `to_fill`: 채움이 필요한 창. `--dry-run`일 때만 표시합니다.
- `filled`: 채움을 요청한 뒤의 조회에서 빠진 봉이 없거나, 채움이 끝난 창. 첫 요청이
  시간 초과여도 재시도 전에 저장이 끝났으면 여기에 셉니다.
- `unfinished`: 빠진 봉이 남은 채 채움이 일부만 끝났거나(`partial`) 아직 계속
  중인(`continuing`) 창. 요청이 `timeout`으로 끝났어도 `continuing`이면 여기에 세고,
  연속 실패에는 넣지 않습니다.
- `failed`: 재시도 후에도 실패한 창. `continuing` 없는 `timeout`도 여기에 셉니다.
- `skipped`: `--resume`이 지나친 창.
- `not_reached`: 중단되었거나 저장 모드 때문에 처리하지 못한 창.

`inserted`는 fillwire가 채움 응답에서 보고한 삽입 봉 수입니다. `unstored`는
채움이 끝났지만 저장소에서 다시 읽을 때 여전히 빠진 봉 수입니다. 거래가 없었던
분도 저장소에 그 사실이 남지 않으면 여기에 포함될 수 있습니다. 마감되지 않은 채
저장된 `forming` 행도 마찬가지입니다. fillwire는 저장된 행을 다시 받지 않으므로
(`fill`은 `none`) 이런 창은 실행할 때마다 `filled`와 `unstored`에 셉니다. `write_mode`에는
확인한 저장 모드(`write`, `dry`, `shadow`)를 표시하며, 모드를 확인하지 못한
경우 빈 문자열을 표시합니다.

실패 없이 끝나면 종료 코드 0입니다. 창 한도 도달도 실패가 없으면 0입니다. 창 또는
DB 조회가 실패했거나 실행이 취소되면 1, 사용법이나 필수 설정에 문제가 있으면 2입니다.
설정이 비었거나 DB 설정의 형식이 잘못되었으면 아무것도 열기 전에 그 변수 이름만
출력합니다. 값은 출력하지 않습니다.
