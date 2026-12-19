# 작업 메모 — hk 9349

목표: 보드 차트에 RSI 패널(7/14/21 Wilder, 30/50/70 점선, 확정 봉만, 형성 봉은 별도 표시·"진행 중", 미수집 갭은 선 끊김)과 SMA/EMA 이동평균선(20/50/200 프리셋, 최대 3개, 차트별 토글·브라우저 기억, N=5 기준 상승/하락/평평 라벨)을 추가한다.

결정/데이터 모양:
- `internal/board/chart_indicators.go`: 서버가 모든 값을 미리 계산해 `chartData.rsi`(기간 7/14/21, 레벨 30/50/70, 확정 시리즈 + 형성 점), `chartData.ma`(SMA/EMA × 20/50/200, slope)로 내보낸다. 브라우저는 고르고 그리기만 한다.
- RSI: Wilder 평활. 첫 `period`개 상승/하락 평균은 단순평균으로 초기화하고 이후 `(prev*(n-1)+cur)/n`. 상승·하락 폭이 모두 0이면 50, 하락 평활이 0이고 상승이 있으면 100.
- 갭(미수집/불명, 부분 봉): 타임라인에서 `gap`으로 두고 선을 끊는다. 또한 RSI 평활과 이동평균 창을 리셋해 갭 사이를 계산으로도 잇지 않는다. 봉 값이 없는 슬롯에는 `{t}`만 있는 빈 점(whitespace)을 보내 Lightweight Charts가 선을 끊게 한다.
- 형성 봉: 마감되지 않은 마지막 봉. 확정 시리즈에는 넣지 않고, 이전 확정 평활값에 형성 종가 한 스텝을 적용한 별도 점을 `forming`으로 내보낸다. 차트에서는 옅은 색(`alpha(accent, .45)`)의 점 표시 전용 시리즈와 "진행 중" 텍스트로 그린다.
- slope: 마지막 `N=5` 값의 첫/끝 상대변화 `|last-first|/|first|`가 `maSlopeThreshold=0.001`(0.1%)보다 크면 상승, 작으면 하락, 그 안이면 평평. 코드와 테스트에 명시.
- UI: `chart.html`에 RSI 주기 select(7/14/21)와 이동평균 3슬롯(kind 없음/SMA/EMA, 기간 20/50/200)을 추가. 선택은 `localStorage` `board.chart.ma`로 모든 폭에서 저장, RSI 주기는 `board.chart.rsi-period`. 패널 토글은 `.chart-panes` 표시만 바꾸고 데이터 재요청 없음. 전화 폭 CSS(36px 터치 높이, select 폭 제한, 줄바꿈)를 먼저 반영.
- `chart.js`: RSI 패널은 보조 패널 컨테이너 안에 생성, 메인 차트 시간 범위와 동기화, 30/50/70 `createPriceLine` 점선. MA 오버레이는 메인 차트에 선 시리즈로 그리고 라벨 `SMA 20 상승` 등을 `chart-ma-labels`에 표시.
- 테스트: `chart_indicators_test.go` (고정 2:1 예시 ≈66.7, 7/14/21 레퍼런스 비교, 갭/부분봉 리셋과 whitespace, 형성 봉 별도·잠정값, SMA/EMA 레퍼런스 값·slope 경계, 차트 데이터/HTML/CSS, node 테스트 실행), `chart-indicators.test.cjs` (실제 chart.js로 RSI 패널 점선·형성 표시·주기 변경, MA 토글·저장·기억·slope 라벨, 패널 토글 무재로드).

검증:
- `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(기존 테스트 포함).
- `node --test internal/board/chart-indicators.test.cjs internal/board/chart.test.cjs internal/board/chart-phone.test.cjs` 통과.

## noticed but not touched
- none
