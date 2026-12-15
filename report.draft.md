# 작업 메모 — hk 9075

목표: pattern-v1에 삼각형(상승·하락·대칭)·쐐기(상승·하락)·박스(rectangle)를 추가한다. 확정 피벗 5개 이상(교대)으로 두 경계선을 적합하고, 첫 종가 돌파(삼각형·쐐기는 꼭지점까지 75% 이전)를 진입으로 보며, 목표(패턴 시작 높이)와 두 손절(마지막 반대 피벗, 돌파 봉의 반대선)을 Pattern에 노출한다.

데이터 모양:
- `chartseries.LinePatternLevels` (Upper/Lower DiamondLine, Height, Target, PivotStop, LineStop, Apex, Bias, BreakWithBias) → `Pattern.Lines`.
- `PatLate = "late"` 상태 추가(75% 이후 돌파, 진입 없음).
- `DetectPatterns` → `linePatterns`: 교대 피벗 구간에서 5개 이상 창을 찾고 긴 창 우선·비겹침 필터.

## Acceptance (brief verbatim)
1. Each kind is found on its synthetic example with the stated lines, target and stops; near-misses are not.
2. Existing tests pass unchanged.

## 검증
- `gofmt` 적용.
- `GOMAXPROCS=4 go test -p 2 -count=1 ./internal/chartseries ./internal/board` 통과.
- 신규 테스트: `TestLinePatternsFromSyntheticSwings` (6 clean kinds + forming/broken/pullback/target/stopped), `TestLinePatternLateBreakAndAgainstBias`, `TestLinePatternNearMisses` (6 near misses), `TestLinePatternChartOverlayAndCandidatesRoute` (overlay boundaries, Korean labels, levels/flags, candidates route).

## noticed but not touched
- hk 9069 risk/reward columns not present in this base; target/stops exposed on `Pattern.Lines` for that work.
- practice-mode input for new families is out of scope per brief.
