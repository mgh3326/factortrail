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
