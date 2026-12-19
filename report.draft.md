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

## review 수정 (head 2d55d5c 이후)
- `r4985792398` (high): `computeMA`에서 형성 봉이 `values`를 지우지 않게 분리. 형성 봉은 SMA/EMA 창만 리셋하고 `values`는 유지해 마지막 5개 확정 값 slope 라벨을 보존; 다음 확정 봉이 오면 그때 `values`를 비움. 미수집/불명/부분 봉은 기존대로 즉시 비움. `TestTrailingFormingBarKeepsConfirmedMASlope`.
- `r4985772775` (major): 지표 계산용으로 차트 창 이전 히스토리를 읽고 표시 output은 `[FirstT, LastT]`로 자름. `marketBars`는 `indicatorWarmupSpan`만큼 이전부터 읽어 `chartInput.warmup`에 분리(표시 봉/피벗/패턴 입력은 기존 범위 유지); Binance는 `1h`(표시 봉 200개 이상)를 제외하고 이전 컷오프로 201봉 추가 조회해 `warmup`으로 넣음(기존 요청 limit 유지). `TestDailyChartLoadsHistoryFor200Presets`, `TestBinanceDailyChartLoadsWarmupHistory`.
- `r4985792401` (medium): 확정/형성 판정을 `b.End`(0이면 `at+step`) 기준으로 변경해 실제 종료 시각을 따름. `TestIndicatorConfirmationUsesActualBarEnd`.
- `r4985792404` (medium): `drawRSI` 매 호출마다 `p.axis.setData(data.bars...)`로 RSI 시간축 갱신. JS `a poll refreshes the RSI pane time axis with the new bar window`.
- 추가(같은 리뷰의 gapBefore/whitespace): 비연속 kr/us에서 `topdown.Consecutive`로 미수집 중간 봉 갭을 타임라인에 삽입해 RSI/MA 리셋(정상 세션 넘김은 연속 유지); JS는 whitespace를 넘기지 않고 값이 있는 구간(run)마다 별도 line series로 그려 Lightweight Charts가 갭을 이어 그리지 않게 함. `TestCompactEquityGapsBreakIndicators`, JS RSI/MA 분리 series 단언.
- 검증: `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(27.344s), `node --test internal/board/chart-indicators.test.cjs internal/board/chart.test.cjs internal/board/chart-phone.test.cjs` 35 pass.

## review 수정 2차 (head 3797172 이후)
- `r4985873066` (high): 1h equity 워밍업을 표시 창 read와 분리. 비연속 시장은 표시 read를 원래 창 `[from-margin, until+margin]`로 유지하고 `indicatorWarmupBars`가 30일 청크(스텔 stored 60,000행 한도 아래)로 `warmup`을 별도 조회. 연속 시장은 기존 `readChartSpan` 청크(40일<60,000행)로 결합 read. `TestEquityWarmupReadsStayChunkedAndKeepRecentBars`.
- `r4985873069` (high): 워밍업 read 실패는 무시하고 표시 창 결과를 유지(연속 결합 read 실패 시 표시 창 read로 폴백; 비연속은 별도 워밍업 오류 무시). `TestChartWarmupFailureDegradesChart`.
- `r4985873074` (medium): RSI 30/50/70 가이드 price line을 첫 run 대신 전체 타임라인 `axis` 시리즈(값 50 스팬)에 부착; 뷰포트가 두 번째 run만 보여도 가이드 유지. JS `RSI pane draws...`에서 owner/axis 스팬 단언.
- `r4985873063` (medium): 컨텍스트/연습 읽기가 30초 캐시에 짧은(워밍업 없는) 결과를 저장해도 full 요청이 워밍업을 잃지 않게 함: 연속 시장은 컨텍스트 read도 워밍업 포함 combined 캐시 결과를 저장하고, 비연속 시장은 warmup을 별도 캐시(`warmups`)에서 full 요청 시 항상 로드. `TestContextFirstCacheStillLoadsDailyWarmup`.
- `r4985873071` (medium): Binance 1h도 표시 창이 가득 찬 경우(요청 count와 같은 수신) 이전 컷오프로 201봉 추가 조회해 warmup으로 넣어 200 오버레이가 첫 표시 봉부터 시작. `TestBinanceHourlyChart200OverlaysStartAtFirstCandle`.
- 검증: `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(28.932s), `node --test internal/board/chart-indicators.test.cjs internal/board/chart.test.cjs internal/board/chart-phone.test.cjs` 35 pass. 기존 테스트 변경 없음.

## review 수정 3차 (head afcffcb 이후, consult-9349-70206adc 적용)
- consult 반영: 표시 결과로 `chartPlotSelection`을 한 번 계산해 그 venue/segment를 워밍업에도 필터링(중복 시 표시 margin 복사 우선, history/display join 인접성 재계산). 비연속 equity 워밍업은 `ReadStoredChart`를 우선 사용하고, stored가 없을 때만 일반 reader를 사용. 30일 청크를 최신-first로 읽어 오래된 청크 실패 시 이미 읽은 최신 suffix를 유지하고, 불완전 캐시는 `DeleteFunc`로 제거해 재시도 가능하게 함. History 캐시 키는 `chartWarmupKey{market,symbol,tf,from,span}`로 coverage를 명시.
- `r4985938882` (high): warmup raw bars를 display 선택 venue/segment로 필터링 후 정렬·dedupe. `TestEquityWarmupSelectsDisplayVenueAndJoinGapResets` (KRX/NTX 같은 날짜 다른 종가, KRX 기준 SMA200/EMA200 값 확인, join 봉 제거 시 200 오버레이 리셋).
- `r4985938880` (medium): RSI 가이드 소유 `axis` 시리즈를 visible 유지(lineVisible/pointMarkersVisible/lastValueVisible/priceLineVisible/crosshairMarkerVisible false, 0–100 autoscale)로 변경. 실제 번들 Lightweight Charts+headless Chrome 테스트 `TestChartIndicatorRendererGuides`로 한 run·두 번째 run 뷰포트·poll shift 후 가이드 선과 30/50/70 축 라벨 확인.
- `r4985938886` (medium): equity warmup은 stored source 구성 시 `ReadStoredChart`로 3초 예산을 즉시 사용(Slow Fillwire가 예산을 소모해 stored fallback이 만료되는 문제 제거). `TestEquityWarmupUsesStoredHistoryWhenFillwireIsSlow`, `TestWarmupOlderChunkFailureKeepsSuffixAndRetries`.
- 검증: `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과, JS 35 pass, `BOARD_TEST_CHROME=... go test -run TestChartIndicatorRendererGuides` one/second/poll 통과.

## review 수정 5차 (head 5bc2e97 이후)
- `r4986074249` (high): stored-first 종료/캐시 완료 판정을 전체 행 수에서 표시 첫 봉으로 이어지는 연속 usable·confirmed warmup run 기준으로 변경(200-period에는 199개 선행 봉 필요). run이 짧으면 bounded Fillwire fallback 후 병합해 부족 구간을 보완하고, 여전히 부족하면 incomplete로 캐시 재시도. `TestEquityWarmupFallsBackWhenStoredRunHasGap` (stored >200행 + -30일 갭, Fillwire가 갭 복구). 이전 head `5bc2e97`에서 실패, 새 head에서 통과.
- `r4986074253` (high): 동일 timestamp에서 저장 partial/무가격 봉보다 Fillwire usable complete 봉 우선; 양쪽 usable이면 stored 우선 유지. display margin 중복도 same usable 기준. `TestEquityWarmupMergeReplacesPartialStoredOverlap` (stored partial + complete Fillwire warmup overlap). 이전 head에서 실패, 새 head에서 통과.
- `r4986103292` (major): continuous combined read가 error 없이 표시 봉을 잃어도 원래 표시 범위를 재시도해 차트 봉 보존; warmup은 optional indicator 입력 유지. `TestChartWarmupEmptyResultKeepsDisplayRead` (empty nil warmup 결과 + 성공 display-only). 이전 head에서 실패, 새 head에서 통과.
- 검증: `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(29.419s). 기존 테스트 변경 없음.

## review 수정 4차 (head ded18c5 이후)
- `r4986050335` (high): stored-first를 유지하되 stored 결과가 선택 venue/segment에 대해 비었거나 `indicatorMaxMAPeriod`(200) 미만이거나 실패한 경우 bounded Fillwire fallback(`s.chart.ReadChart`, 같은 warmup 예산)으로 읽고 병합(중복은 stored 우선)하도록 수정. stored가 비어도 완전한 결과로 캐시하지 않고 fallback 결과가 없으면 incomplete로 표시해 재시도. warmup 캐시 키에 venue/segment 포함. `TestEquityWarmupFallsBackToFillwireWhenStoredIsEmpty` (stored_unavailable + KRX daily Fillwire history) 추가, 기존 slow Fillwire healthy storage 테스트 유지.
- 검증: full board 29.421s PASS, JS 35 pass, renderer test PASS. reviewer subagent는 API 인증 오류로 실패해 변경 라인 전체 self-review 수행.
