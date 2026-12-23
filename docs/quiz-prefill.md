# 퀴즈 차트 과거 봉 채우기

`factortrail quiz-prefill`은 퀴즈 목록의 문항을 읽고, 각 차트의 첫 조회에
필요한 과거 봉을 fillwire에 채워 달라고 요청합니다. 공개 초점에 필요한 이력도
포함합니다. 공개된 문항은 근거가 가리키는 과거 봉과 문제 시점 뒤에 표시할 봉까지
포함합니다. 12h 차트는 4h 봉을 만드는 분봉을 채웁니다.

같은 종목과 간격의 겹치는 범위를 합친 뒤 UTC 기준으로 나눕니다. 분봉 창은 하루,
일봉 창은 최대 1,000일입니다. 종목 이름 순으로 진행하고 각 종목과 간격의 최신
창부터 읽습니다. 이미 저장된 창은 건너뛰고, 저장 모드가 `write`인 창만 채웁니다.
재실행하면 아직 빠진 봉이 있는 창에만 채움을 요청합니다.

## 실행

`zone-record`와 같은 serve 역할의 `FACTORTRAIL_PREDICTIONS_POSTGRES_DSN`,
보드와 같은 `FACTORTRAIL_CHART_API_URL`과 `FACTORTRAIL_CHART_API_TOKEN`을 사용합니다.
명령은 퀴즈 DB를 읽기만 하며 봉 저장은 fillwire가 맡습니다.

```sh
factortrail quiz-prefill --dry-run
factortrail quiz-prefill
factortrail quiz-prefill --pause 10s --max-windows 50
```

`--dry-run`은 저장된 봉만 읽어 채움이 필요한 창을 셉니다. 일반 실행은 채움을
요청한 뒤 `--pause`만큼 기다려 저장 여부를 다시 확인합니다. 기본값은
`5s`이고 허용 범위는 `1s`부터 `60s`까지입니다. 실패하면 60초를 기다린 뒤 같은 창을
한 번 더 시도합니다. `--max-windows`의 기본값은 200이며 1부터 2,000까지 지정할 수
있습니다. 같은 창의 재시도는 한도에 중복으로 세지 않습니다.

## 결과 읽기

표준 출력에는 JSON 한 줄을, 표준 오류에는 진행 상황을 출력합니다.

| 항목 | 의미 |
| --- | --- |
| `dry_run` | 저장된 봉만 조회한 실행 여부 |
| `questions`, `skipped_questions` | 목록에서 읽은 문항 수와 차트를 지원하지 않아 건너뛴 문항 수 |
| `truncated` | 목록 조회 결과가 문항 조회 상한에 도달했는지 여부 |
| `stopped` | 전체 처리 시 빈 문자열, 채움 창 한도 도달 시 `max_windows`, 세 창 연속 실패 시 `failures`, 신호로 중단 시 `cancelled` |
| `series` | `symbol`과 `interval`(`1m`, `1d`)별 집계 |

각 집계에서 `stored`는 처음 조회에 빠진 확정 봉이 없었던 창입니다. `to_fill`은
채움이 필요한 창이며 `--dry-run`일 때 표시합니다. `filled`는 채움을 마친 창,
`unfinished`는 봉이 남은 상태에서 채움이 일부만 끝났거나 계속 중인 창,
`failed`는 재시도 후에도 실패한 창입니다. 중단되었거나 저장 모드로 인해 처리하지
못한 창은 `not_reached`에 포함합니다. 이 창 수를 합하면 `windows`입니다.

`inserted`는 fillwire가 채움 응답에서 보고한 삽입 봉 수입니다. `unstored`는
채움이 끝났지만 저장소에서 다시 읽을 때 여전히 빠진 봉 수입니다. 거래가 없었던
분도 저장소에 그 사실이 남지 않으면 여기에 포함될 수 있습니다. `write_mode`에는
확인한 저장 모드(`write`, `dry`, `shadow`)를 표시하며, 모드를 확인하지 못한
경우 빈 문자열을 표시합니다.

실패 없이 끝나면 종료 코드 0입니다. 창 한도 도달도 실패가 없으면 0입니다. 창 또는
DB 조회가 실패했거나 실행이 취소되면 1, 사용법이나 필수 설정에 문제가 있으면 2입니다.
