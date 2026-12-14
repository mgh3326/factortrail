# 작업 메모 — hk 8879

목표: 보드 후보 상세(`/symbol?run=…`)의 빈 차트 박스와 긴 텍스트를 고치고, 정적 파일을 긴 캐시·버전 URL로 바꾼다. 차트 성능(hk 8880), 검색/Binance(hk 8882), AT 코드는 건드리지 않는다.

데이터 모양: `chartView` (Notes, StatusRows, StatusMore) ← `chartUnknown{Field,Reason}` (AT retro/v1 envelope `unknowns`) and `statusPivot{price *big.Rat, row}` ← 확정 피벗. 정적 파일: `assetTypes` → `assetVersion` (sha256 12 hex) → `assetURL` 템플릿 함수.

Playbook: feature, thin end-to-end path (템플릿 테스트 먼저 → 실패 확인 → 수정).

## Acceptance (brief verbatim)
Template test for scripts; unit tests for the unknown filter and the nearest-levels default; asset response header test; screenshot or rendered HTML excerpt of /symbol?run=… in the PR body.

## 진행
- [x] 1. symbol.html에 lightweight-charts 다음 chart.js 로드 추가 (pivotChartURL 블록 안). 템플릿 테스트 `TestPagesThatEmbedTheChartLoadBothScripts`가 수정 전 실패(symbol.html), 수정 후 통과. 실제 렌더 테스트 `TestSymbolRunPageLoadsTheChartWithItsScripts` 추가.
- [x] 1. chart.js `line()`: 점들의 시간이 엄격히 증가하지 않으면 시리즈를 만들지 않고 건너뜀; `setData` try/catch. Fib 호출부는 null 가드.
- [x] 2. `chartUnknownNotes`: `data.N.(missing_reason|reason)` + `not_applicable` 제거; 나머지 행 단위 불명은 사유별 한 줄("행 N개"); 그 밖의 unknown은 기존 한 줄. 참고 문구는 `<details class="chart-notes">`로 접음.
- [x] 3. `nearestLevels`: 마지막 마감 기준 위·아래 가까운 3개씩만 `StatusRows`, 나머지는 `<details class="chart-more">` 접힘(개수 표시). 마감 같은 수준은 아래 쪽으로 셈. 마감 알 수 없으면 아무것도 숨기지 않음. 채널·그린 선 행은 항상 표시. 폴링 재렌더 때 열린 상태 유지(chart.js).
- [x] 4. `mountAssets`: 템플릿은 `{{asset "x"}}`로 `?v=<hash>` 링크. `v`가 현재 해시와 같으면 `private, max-age=31536000, immutable`; 아니면 기존 `no-store` 유지. `private`인 이유: 보드는 운영자 접근 제어 뒤에 있어 공유 캐시에 두지 않음.

## 검증
- `gofmt -l internal/board` 깨끗, `go vet ./internal/board` 통과.
- `GOMAXPROCS=4 go test -p 2 -count=1 ./internal/board` 통과 (전체 패키지; DB 테스트 없음).
- 뮤턴트: `levelsEachSide = 100`으로 바꾸면 `TestChartLevelTableCollapsesLevelsBeyondTheNearestThree` 실패 → 복원 확인.
- JS 프로브(node, 스텁 LW): `/private/tmp/claude-501/s/323894018729/scratchpad/chartjs-probe.js`. 원본 chart.js는 Fib 리드에서 `Value is null`로 중단; 새 chart.js는 해당 리드만 건너뛰고 피벗 선을 그림; 폴링 스왑 후 열린 `chart-more` 유지 확인.
- 렌더 발췌: `/private/tmp/claude-501/s/323894018729/scratchpad/symbol-run.html`(run 페이지 스크립트 4개), `/private/tmp/claude-501/s/323894018729/scratchpad/chart-fragment.html`(접힌 참고·나머지 수준).
- 정적 파일 해시: lightweight-charts `c7dda807d662` (핀 SHA와 같은 접두).

## 주의
- `report.draft.md`는 이전 PR들과 같이 저장소에 추적됨; 이번 작업 메모로 덮어씀.
- 실제 운영 페이지 스크린샷 아님: httptest 렌더 발췌. 라이브 확인 안 함.

## noticed but not touched
- 폴링 `chart.js`의 `poll.notes`는 사용되지 않음(서버에서만 렌더).
- Fib 리드가 `from_t == last_t`인 경우 선이 아예 그려지지 않음(이전엔 전체 차트 중단). 의도된 동작이지만 Fib 라벨은 사라짐.
