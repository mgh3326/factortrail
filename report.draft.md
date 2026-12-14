# 작업 메모 — hk 8986

목표: `/patterns`에 pattern-v1 후보를 시장·시간대별로 모아 보여 준다. detector는 바꾸지 않고 `chartFor`가 만든 chart payload의 `Patterns`를 읽으며, zone 목록의 스캔·캐시·실패 행 방식을 공유한다.

데이터 모양: `scanSymbol{Symbol,Name}` → `scanUniverse` 공유 스캔 → `patternCandidate{jPattern, 거리, 상태군}` → `patternsPage`. KR/US 대상은 `PatternUniverseRow{Symbol,Name,AverageValue,Bars}`를 reader가 읽고 Go의 순수 선택기가 20봉·임계값·상한·정렬을 적용한다.

Playbook: feature — 데이터 형태와 universe 선택기, 공유 스캔 추출, 그 다음 `/patterns` end-to-end.

## Acceptance (brief verbatim)
1. `go test ./internal/board/... ./internal/chartseries/...` passes, including the Do 4 tests; existing zone tests pass without edits to their assertions.
2. `/patterns` lists binance 1h/1d, KR 1d and US 1d groups with the row fields, filters and default sort described above.
3. Universe rules (thresholds, caps, ordering) are implemented as stated and tested.
4. No write to any database; detector code is not modified.

## 진행
- [ ] universe reader와 선택기
- [ ] 공유 scan helper 추출, zone 동작 보존
- [ ] `/patterns` handler/template/nav
- [ ] 행·필터·정렬·reason row 테스트

## noticed but not touched
- 없음(아직)
