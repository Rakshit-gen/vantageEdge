# Benchmarks

## Rerun on 5663a42 (2026-12-11)

Apple M4 (10 cores), macOS arm64, Go 1.25. Load generator, gateway, mock origin, PostgreSQL 14 and Redis 8 on one host over loopback. 64 closed-loop workers, 2 s warmup, 10 s measurement, zero origin delay, ~220 byte JSON body. A request counts as an error unless it returns 200 with a body; all three runs had zero errors. Median of three runs, min-max in brackets:

| Path | Requests/s | p50 | p99 |
|---|---:|---:|---:|
| Direct origin | 163,294 (160,883-186,577) | 0.32 ms | 1.45 ms |
| Pass-through | 68,034 (56,083-70,208) | 0.82 ms | 2.96 ms |
| Cache hit | 59,797 (55,549-63,520) | 0.92 ms | 3.36 ms |
| Redis rate limiting | 34,678 (30,142-39,171) | 1.63 ms | 5.55 ms |

Gateway pass-through adds about 0.5 ms at p50 and 1.6 ms at p99 over a direct origin call. Config changes reached the gateway in 2.06 ms p50 (n=24).

```sh
go run ./cmd/loadtest -conns 64 -warmup 2s -duration 10s
```

The same harness on the audited commit `1a9cc8a`, same machine and services, gave 29,289 pass-through, 14,886 cache-hit and 10,288 rate-limited requests/s (one 3 s run). Most of the gap to the audit's figures therefore comes from code that changed since then. The rest is likely the audit host. Everything shares one machine, so these numbers show the gateway's cost relative to a direct call, not production capacity.

## Independent audit (commit 1a9cc8a)

The independent audit measured commit `1a9cc8af4eed1d83614a35cd0165522e4963073c` on an Apple M4 running macOS arm64 and Go 1.25.4. The load generator, gateway, mock origin, PostgreSQL and Redis shared one host. Results below are medians of three runs with 64 closed-loop workers, one second of warmup, three seconds of measurement and zero injected origin delay. The harness counted completed attempts and the audit reported no emitted error line. Payload size and successful-throughput breakdown were not recorded.

| Audited path | Attempts/s | p99 |
|---|---:|---:|
| Direct origin | 87,312 | 3.02 ms |
| Pass-through | 9,734 | 44.57 ms |
| Cache hit | 5,555 | 51.48 ms |
| Redis rate limiting | 4,516 | 50.62 ms |

Baseline command from the repository with disposable dependencies configured:

```sh
go run ./cmd/loadtest -conns 64 -warmup 1s -duration 3s
```

The audit also scheduled 200 requests/s for 12 seconds per path, with 2,400 successes in each run. Direct fixture p99 was 3.27 ms and cache-enabled gateway p99 was 4.75 ms. That experiment used a separate Python origin and a different gateway pipeline from the pass-through test.

No controlled repeat was performed on the remediated commit. The discrepancy with earlier README figures remains unexplained. A qualification campaign needs independent generator and system resources, identical origin workloads, explicit payload sizes, open-loop offered-load steps and success/error accounting. Measure public, authenticated, cached, uncached, quota-enabled and combined pipelines. Capture CPU, heap, mutex and block profiles, allocation benchmarks, runtime metrics, Redis command and latency statistics and PostgreSQL pool and query statistics. Retain raw samples with commit SHA, versions, topology, CPU and memory limits, and successful throughput.
