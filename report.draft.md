# 작업 메모 — hk 9004

목표: 연습 모드에서 컵앤핸들을 클릭으로 기록하고, pattern-v1과 같은 수준 계산으로 돌파 절반·리테스트 절반의 결과를 평가한다. 가장 작은 변경은 기존 연습 기록 흐름에 `cup_handle` kind와 앵커 저장을 더하고, 판정만 분기하는 것이다.

데이터 모양: `predictions.PracticeRow`에 `Cup *PracticeCupAnchors`(왼쪽 림·컵 바닥·오른쪽 림·핸들 저점의 봉 시각과 가격)를 추가한다. `chartseries.CupHandleLevels`가 넥라인/깊이/최소·최대 목표를 계산하는 유일한 구현이며, 탐지기와 보드가 함께 사용한다. 결과는 `practiceOutcome.Cup` 안의 돌파 절반·리테스트 절반(진입, 청산, R)이다.

선택: 오른쪽 림을 추론하지 않고 네 번째 클릭으로 받는다. 클릭 순서는 왼쪽 림 → 컵 바닥 → 오른쪽 림 → 핸들 저점이다. 수식을 JavaScript에 복사하지 않기 위해 첫 저장 요청은 서버가 수준을 계산한 미리보기로 돌려주고, 확인한 뒤 두 번째 요청이 저장한다. 미리보기 선은 기존 패턴 오버레이(JSON)를 재사용한다.

Playbook: feature, thin end-to-end path, verified units.

## Acceptance (closed contract)
1. `go test ./internal/board/... ./internal/chartseries/... ./internal/providers/predictions/...` passes, including the Do 4 tests (DB tests may be CI-only).
2. Level formulas come from chartseries code, not a copy.
3. Evaluation follows the half/half entry, handle-low stop and min/max exits above, using only bars after the cursor.
4. Any migration is additive and in schema factortrail only.

## 진행
- [ ] chartseries 수준 계산 helper 추출 및 탐지기 재사용
- [ ] PracticeRow/마이그레이션 앵커 저장
- [ ] 연습 차트 클릭 입력과 서버 미리보기
- [ ] 두 절반 결과 평가
- [ ] synthetic bars 및 수준 일치 테스트

## noticed but not touched
- hk 8986의 패턴 목록 페이지는 별개 작업이라 건드리지 않는다.
