# Recorded auto_trader get_bars responses

Each JSON file records one `retro/v1 get_bars` response from
`auto_trader` origin/main `d0b3d3d4322` (`app/services/retro_v1/get_bars.py`).
The recorder called `read_get_bars` with the fixture's `request` and the rows in
`store`, using the same fake session shape as AT's own unit tests, a fixed clock
(`2026-12-21T04:00:00Z`), and validated each response with the pinned
`GetBarsResponse` contract schema.

`internal/getbars/parity_test.go` feeds the same `store` rows to the Factortrail
direct reader through its `Store` interface and compares the whole response map
with the recorded `response` field.
