# Benchmarks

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
