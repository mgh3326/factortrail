# 작업 메모 — hk 9215

목표: OB/FVG 연습 판정을 사다리 체결(25/25/50), 평균 진입가, 터치 손절, T1 절반 청산 후 평단 손절, 잔여 물량 T2/기한 종가 청산과 R 보고로 바꾸고, FVG에 형성 파동 극값 T1을 표시한다.

데이터 형태:
- `fairValueGap.T1`: 형성 파동의 극값(상승은 고가, 하락은 저가). 기존 박스·손절·상태 이력은 유지.
- `practiceOutcome.Ladder`: `order_block`/`fvg`에만 추가되는 읽기 전용 판정 결과. 기존 `Result`, `Touches`, `Provisional`은 유지.
- T2는 기존 저장 필드 `RRTarget`을 유효한 2차 목표로 읽는다. 비어 있는 기존 기록은 T2 없이 기한 종가 청산한다.

검증 단위:
1. FVG T1 단위/렌더 테스트.
2. 사다리 판정 테이블 테스트와 연습 기록 렌더 테스트.

## noticed but not touched
- 없음(진행 중)
