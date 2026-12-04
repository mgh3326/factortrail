# Work notes — hk 8404

Goal: cut the pi load from the KR movers board and the Fillwire tape (follow-up to merged #40): no snapshot lock during the movers read, failed reads retried on the next poll, session-only polling/tape reads, pooled Redis connections, explicit tape gate with a startup log.

Data shape: moverSnapshot {data, err, fetchedAt, failedAt, inflight}; server {movers, moverTrades, moverSnapshot}; boarddata.Redis over redigo Pool (MaxIdle 4); kistape.Reader with Session gate; config.BoardData.LiveTape + LiveTapeEnabled; tapeGate/emitTapeState in cmd.

Playbook: perf — one change per measurement, thin end-to-end path then edges. Acceptance is the closed two-item list from the brief.

Phases: [x] snapshot single-flight + negative TTL; [x] session-gated refresh/cached reads; [x] tape session gate; [x] Redis pool; [x] tape setting + log; [x] changed-package tests + vet; [ ] report/PR/READY.

Checks: `GOMAXPROCS=4 go test -p 2 -count=1` on internal/board, internal/providers/kistape, internal/providers/boarddata, internal/config, cmd/factortrail — all ok. `go vet ./...`, `go build ./...` clean. Full `go test ./...` left to CI per fleet-v1 host safety (DB integration).
