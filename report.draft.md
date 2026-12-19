# 작업 메모 — hk 9375

목표: 차트 연습 모드에서 (1) 라이브 차트와 같은 오버레이 토글(패턴·OB·FVG·채널·거짓 돌파·피보나치·피벗)을 제공하고 연습 모드에서는 모두 기본 OFF로 브라우저별 기억, (2) start 없이 시작하면 커서를 마지막 데이터 - 60봉으로, (3) 1h/4h/12h/1d 시간단위 링크가 같은 커서 시각을 유지하며 새 시간단위의 커서 시각 이하 최근 마감 봉으로 스냅, (4) 연습 모드에서 수평선·박스 그리기를 라이브 차트 선과 같은 저장소에 연습 표시(practice_cursor_at)와 커서 시점 스코프로 저장.

결정/데이터 모양:
- `internal/providers/predictions/migrations/0035_chart_lines_practice.sql`: `chart_lines`에 `practice_cursor_at timestamptz` 추가(null이면 라이브/리플레이 선), `kind`에 `box` 추가(두 앵커: 왼쪽/오른쪽 봉의 시각과 두 가격 = 박스 상·하단), `chart_lines_practice_cursor` CHECK(2017-01-01 이후, created_at 이전, tf 정렬, replay_as_of 없음, horizontal/box만, 모든 앵커가 커서 이전), `chart_lines_box_width` CHECK(p1<>p2), retire-only 트리거에 practice_cursor_at 포함.
- `predictions/lines.go`: `Line`/`LineRow`에 `PracticeCursorAt`, `KindBox`, `AnchorCount(box)=2`, `LineModePractice`, `LineFilter.ExcludePractice`; `Validate`가 스키마와 같은 규칙을 미리 검사(박스 평평 금지, 연습 선은 horizontal/box, 커서 정렬, 앵커 <= 커서, replay와 동시 지정 금지); `ListLines` SQL의 live는 연습 선 제외, AsOf 활성 시각은 `COALESCE(replay_as_of, practice_cursor_at, created_at)`.
- `board/chart_drawn.go`: `drawnAt`은 practice_cursor_at 우선(연습 선은 그려진 커서부터 판단/표시), `placeDrawn`이 box를 상·하단/좌·우 슬롯으로 배치, `jDrawn.Box`로 브라우저에 전달, 상태 행은 상단/하단.
- `board/chart_practice_lines.go`: 연습 페이지에서 `draw=line`(horizontal/box) 저장, `draw=retire` 해제; 저장 시 커서 봉 시각을 `practice_cursor_at`으로 기록, 검증 실패는 `chart-line-err` 메시지로 422, 성공은 같은 커서의 연습 URL로 303.
- `board/chart_practice_fakeout.go` `practiceLines`: 기존처럼 `AsOf: cursor.End`·`AnchorsThrough: cursor.At`으로 조회하므로 연습 선은 그려진 커서 전에는 보이지 않고, 은퇴한 연습 선은 모든 커서에서 제외.
- `board/chart_draw.go` `activeLines`: `ExcludePractice: true`와 Go 필터로 라이브 차트는 연습 선을 그리지도 판단하지도 않음.
- `board/chart_practice.go`: 기본 커서 `practiceStartIndex(count)=max(0, count-1-60)`, 커서/시작 스냅 `practiceSnapIndex`, 헤더 `.chart-tf` 링크는 현재 커서 시각을 유지해 `practiceURL(tf, cursor)`로 연결. 구조 연습도 같은 기본/스냅 헬퍼 사용.
- `chart_practice.html`: 섹션에 `data-practice-overlays`, 피벗/채널/피보나치/OB/FVG/패턴/거짓 돌파/유동성 체크박스 모두 unchecked, `.chart-draw` 폼(수평선·박스), 연습에 그린 선 목록/해제 폼, 시간단위 nav.
- `chart.js`: `data-practice-overlays`가 있으면 오버레이 토글을 `board.chart.practice.toggle.<name>`로 모든 폭에서 읽고 저장; 피벗/채널 선·피벗 마커 토글 추가(라이브 차트는 토글이 없어 기존처럼 항상 표시); `obLayer.drawnBoxes`와 `paintDrawnBoxes`로 박스 채움/테두리 렌더링; `initDraw`에 box(점 2개) 미리보기와 앵커 수집 추가; 연습 선 종류 선택 중에는 계획 폼 탭을 무시.

테스트:
- `internal/board/chart_practice_ux_test.go`: 기본 커서(61/121/130봉), 명시적 start, 스냅(경계/사이/이후/이전), 시간단위 링크와 1h 10:00→4h 08:00 스냅, 연습 박스/수평선 커서 전·당시·후 표시와 라이브 차트 제외/해제, 거부 케이스(trend·미래 앵커·평평 박스), 연습 페이지 토글 기본 OFF 마크업/그리기 폼.
- `internal/providers/predictions/lines_practice_test.go`: box/연습 선 Validate, 정규화, 0035 마이그레이션 임베드.
- `internal/board/chart-phone.test.cjs`: 연습 토글 기본 OFF·브라우저 기억(폰/와이드), 피벗/채널 토글 표시, 박스 렌더링, 박스 두 점 미리보기/앵커 채움.
- 기존 테스트 헬퍼 2곳은 새 필드를 반영하도록만 확장(`memLines`가 PracticeCursorAt/모드 필터 지원, chart-phone 하네스에 연습 토글·draw form 지원 추가); 기존 단언은 변경 없음.

검증(실행 예정/완료):
- `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(30.375s).
- `GOMAXPROCS=4 go test -p 2 ./internal/providers/predictions -run '...'` 통과.
- `node --test internal/board/chart.test.cjs internal/board/chart-indicators.test.cjs internal/board/chart-phone.test.cjs` 42 pass.

## noticed but not touched
- none

## review 수정 1차 (head 81edbde 이후)
- r4988800579, r4988800632 (high): 시간단위 링크에 원본 캔들 종가 `cutoff`를 실어 보내고 `practiceCutoffIndex`로 대상 시간단위에서 종가가 cutoff 이하인 최신 마감 봉만 고른다. 없으면 차트 대신 안내 상태를 표시한다. 스텝/저장 링크는 기존 bar open 커서 유지. `TestPracticeTimeframeLinksKeepCursorAndSnap`, `TestPracticeTimeframeLinkWithoutEarlierTargetBarIsUnavailable`.
- r4988800580 (high): 연습 차트에서 커서까지 자른 봉과 피벗으로 `addPracticeFakeouts`가 `Data.Fakeouts` 마커를 만든다. `TestPracticeFakeoutMarkersUseOnlyBarsUpToCursor`, JS fakeout 토글 테스트.
- r4988800626 (high): 연습 선을 `chart_lines`가 아닌 별도 테이블 `chart_practice_lines`에 저장해 롤백 시 옛 릴리스가 읽지 않는다. `chart_lines`/`lines.go` 라이브 경로는 원상 유지. 마이그레이션 임베드 테스트가 `chart_lines` 미변경을 단언.
- r4988800582 (medium): Binance 연습에서도 `in.pivots` 정상 경로로 피벗·피보나치·오더블록을 생성. `TestBinancePracticeShowsPivotsFibAndOrderBlocks`.
- r4988800590 (medium): 한 봉 차트의 수평선(t1==t2)을 chart.js가 price line으로 렌더링. `TestPracticeHorizontalLineOnFirstCandle`, JS one-candle price line 테스트.
- r4988800593 (medium): `ListPracticeLines`가 LIMIT 전에 retired practice 행을 제외(쿼리), 라이브/리플레이 선은 기존 AsOf 은퇴 의미 유지. `TestPracticeLinesExcludeRetiredBeforeLimitAndRetireAtCursor`.
- r4988800595, r4988800635 (medium): 연습 선 해제는 `GetPracticeLine(id)`로 정확히 조회해 symbol·tf·현재 커서 가시성(커서 종료 이전, 앵커 <= 커서)을 확인 후 해제. `TestPracticeLinesExcludeRetiredBeforeLimitAndRetireAtCursor`.
- r4988800641 (medium): 박스는 `practice_cursor_at NOT NULL`인 연습 전용 테이블/검증에만 존재하고 라이브 `chart_lines` 저장은 기존 종류만 허용. `TestPracticeLineValidate`, `TestLiveChartLineSaveStillRejectsBox`.
- 검증: `GOMAXPROCS=4 go test -p 2 ./internal/board -count=1` 통과(31.334s), predictions 선 테스트 통과, `node --test ...` 44 pass.
- outside-diff (head 81edbde review bodies): chart_drawn.go:275 high/medium → practice 선은 커서 캔들 종료 후에만 fakeout 경계(`TestPracticeLineIsFakeoutBoundaryOnlyAfterItsCursorCandle`); chart_practice.go:147 medium → cutoff 주변 윈도우 조회(`practiceInputUntil`, `TestPracticeDailyDefaultCursorSwitchesToOneHourWindow`); chart.js:1533 medium → 피벗 토글 시 readout 라벨 숨김/갱신(JS 테스트); chart_draw.go:204 medium → 연습 선이 별도 테이블이라 라이브 chart_lines/retire와 분리(`TestLiveRetireCannotRetirePracticeLine`). head 2d33db2.
