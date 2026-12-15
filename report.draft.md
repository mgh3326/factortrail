# 작업 메모 — hk 9090

목표: /patterns에 저장된 barlab 패턴 이벤트(chart_pattern_events/stats) 기반 프리셋 스크리너 탭을 추가한다. kr/us/upbit/binance 시장 탭과 1d(1h/4h 존재 시) 시간 단위 탭, 6개 고정 프리셋(돌파 임박, 돌파 후 되돌림, 검증된 패턴 돌파, 거래량 동반 돌파, 실패 돌파 반전, 하락 패턴)과 손익비·이력 컬럼, 차트 링크, 실행 시각·한 세션 초과 경고를 표시한다.

구현:
- `internal/board/pattern_screener.go`: `PatternStoreReader` 인터페이스, `WithPatternStore`, 저장 이벤트 파싱(anchors 원문 유지), 프리셋 필터, 나이 계산(입력 기준 봉 수), 넓은 손절 우선 손익비, 최신 실행 기준 한 세션 초과 판정, 행/페이지 구성.
- `internal/board/pattern_screener.html`: 시장/시간단위/프리셋 탭과 저장 이벤트 테이블.
- `internal/providers/boarddata/pattern_screener.go`: 최신 실행, 에피소드별 마지막 상태 이벤트, 최신 실행의 kind/direction 기본 통계를 읽는 고정 SQL.
- `cmd/factortrail/main.go`: boardRSI가 있을 때 `WithPatternStore`.
- 기존 `/patterns`는 `WithPatternStore`가 없으면 기존 라이브 스캔 동작 유지(기존 테스트 무변경).
- 테스트: `internal/board/pattern_screener_test.go`.

검증:
- `GOMAXPROCS=4 go test -p 2 ./internal/board ./internal/providers/boarddata ./cmd/factortrail -count=1` 통과.

## noticed but not touched
- barlab은 현재 1d만 기록하지만 AT 스키마/board 탭은 1h/4h를 지원한다.
- 암호화폐 이벤트에는 이름 컬럼이 없어 symbol만 표시된다(주식은 symbol universe 이름 사용).

## review 수정 (head 0a26531 이후)
- `candidate.age`: kr/us는 `chartseries.RegularBarsBetween`으로 거래 세션/정규장 봉 수를 계산(주말·휴장 제외), upbit/binance 연속 봉은 기존 경과 시간 계산 유지.
- RR 행 `Currency`: `patternEventRiskReward`에서 `storedPatternCurrency(market, event.Symbol)`로 설정해 upbit·비USDT binance 페어 수량 계산이 통화 불일치로 비지 않게 함.
- 4h 시간 단위: `storedPatternTFSupported`로 binance만 4h를 허용하고 실행/탭 목록에서 비지원 조합 제외; 차트 링크는 `chartMarketStep`이 0이면 1h로 폴백.
- `readListBudget`을 저장소 읽기(`ReadPatternRuns`/`ReadPatternStore`) 전에 호출해 same-origin 검사와 응답 헤더가 모든 경로에 적용되게 함.
- `ReadPatternStore`의 실행·이벤트·통계 읽기를 하나의 read-only repeatable-read 트랜잭션으로 묶음.
- `docs/service.md` reader 목록에 `chart_pattern_runs`/`events`/`stats`와 쓰는 열 추가, AT 쪽 GRANT는 AT 별도 마이그레이션이라고 명시.
- 테스트: `TestStoredPatternAgeCountsTradingBars`, `TestStoredPatternRiskRewardUsesStoredQuoteCurrency`, `TestStoredPatternsHideUnsupportedTimeframesAndGuardChartLinks`, `TestStoredPatternsCheckBudgetBeforeStoreReads`. 기존 픽스처의 오래된 후보(VEROLD/FAILOLD) 날짜를 거래 세션 기준으로 3세션 초과하게 조정.
