## Load rehearsal 2026-10-30T19:23:54Z

### Server host

| | |
|---|---|
| OS | macOS 26.6.2 (Darwin 25.6.0 Darwin Kernel Version 25.6.0: Fri Jul 31 19:11:03 PDT 2026; root:xnu-12377.161.14~5/RELEASE_ARM64_T8132 arm64) |
| CPU | Apple M4 |
| Logical CPUs | 10 |
| Memory | 24.0 GiB |
| Disk | /dev/disk3s5 on /System/Volumes/Data, 460 GiB |

### Run

- Deployment: `tools/qa` compiled HTTPS `flip web` (/Users/zach/Code/osrs-ticket-467/onecpu/flip) at https://127.0.0.1:50948, fake Wiki
- 25 active Test Accounts with Paid access, two Linked devices each, one active; every Account from 127.0.0.1; set up through production routes in 4m4s
- Scheduler interval 300s; Quote pool 43 items outside the Market Snapshot; 9 admitted items mark full pipelines
- Representative: one interaction per Account every 30s (recommendation, quote, last-buy, decision, slot-change); 10 requests/s sustained; 50-request bursts every 1m0s; 8-item cold Quote burst then refreshes every 1m0s; tax config every 1m0s, evidence every 5m0s on UTC boundaries, idle Recommendations every 10m0s
- Resilience: every Account sends 30 Recommendations every 30s (60/min) beside its intended Plugin traffic; Account bursts are staggered
- Phases: warm-up 5m0s; resilience 5m0s; recovery 5m0s;

### Measures

| Measure | Value |
|---|---|
| p95 latency, soak, normal | 0.0 ms (0 requests) |
| p95 latency, soak, during scheduler cycle or backup | 0.0 ms (0 requests) |
| p95 latency, warm-up | 38.3 ms (3279 requests) |
| p95 latency, resilience | 63.1 ms (8663 requests) |
| p95 latency, recovery | 35.5 ms (3279 requests) |
| Peak resident plus swapped memory during setup | 480.2 MiB (480.2 MiB resident + unknown swapped) (signing in Test Accounts and linking devices) |
| Peak resident plus swapped memory under load | 504.4 MiB (504.4 MiB resident + unknown swapped) |
| Soak resident plus swapped memory, first -> last | 0.0 MiB -> 0.0 MiB (+0.0%) |
| Scheduler cycles completed | 3; timed durations 100ms 100ms 100ms; gaps 5m0s 5m0s |
| Full market pipelines at the fake Wiki | 3 (0 not explained by a scheduler cycle) |
| Fake Wiki requests | /1h 7, /latest 8, /mapping 1, /timeseries 134 |
| Database-busy lines in the server log | 0 |
| Journal integrity after resilience | ok |

Scheduler cycle stages from the server log, in order:

```
[server] 2026/10/30 15:23:54 flip web: market pass scored in 96ms: bulk fetch 1ms, prefilter history 1ms, prefilter 9 of 52 items 0s, timeseries fetch 8ms, series 5ms, score 240m 42ms, score 480m 39ms
[server] 2026/10/30 15:28:54 flip web: market pass scored in 130ms: bulk fetch 1ms, prefilter history 2ms, prefilter 9 of 52 items 0s, timeseries fetch 22ms, series 12ms, score 240m 56ms, score 480m 36ms
[server] 2026/10/30 15:33:54 flip web: market pass scored in 134ms: bulk fetch 3ms, prefilter history 2ms, prefilter 9 of 52 items 0s, timeseries fetch 18ms, series 18ms, score 240m 56ms, score 480m 36ms
[server] 2026/10/30 15:38:54 flip web: market pass scored in 133ms: bulk fetch 3ms, prefilter history 2ms, prefilter 9 of 52 items 0s, timeseries fetch 20ms, series 12ms, score 240m 57ms, score 480m 39ms
```

Resident plus swapped memory over time (MiB), from load start; setup samples come before it:

```
-4m3.72s    70.8  before load: creating Test Accounts
-4m1.24s    70.8  before load: creating Test Accounts
-3m53.72s   407.7  before load: signing in Test Accounts and linking devices
-3m43.72s   479.8  before load: signing in Test Accounts and linking devices
-3m33.72s   479.8  before load: signing in Test Accounts and linking devices
-3m23.72s   479.8  before load: signing in Test Accounts and linking devices
-3m13.72s   479.8  before load: signing in Test Accounts and linking devices
-3m3.72s   479.8  before load: signing in Test Accounts and linking devices
-2m53.72s   479.9  before load: signing in Test Accounts and linking devices
-2m43.72s   479.9  before load: signing in Test Accounts and linking devices
-2m33.72s   479.9  before load: signing in Test Accounts and linking devices
-2m23.72s   480.0  before load: signing in Test Accounts and linking devices
-2m13.72s   480.0  before load: signing in Test Accounts and linking devices
-2m3.72s   480.0  before load: signing in Test Accounts and linking devices
-1m53.72s   480.0  before load: signing in Test Accounts and linking devices
-1m43.72s   480.0  before load: signing in Test Accounts and linking devices
-1m33.72s   480.0  before load: signing in Test Accounts and linking devices
-1m23.72s   480.0  before load: signing in Test Accounts and linking devices
-1m13.72s   480.0  before load: signing in Test Accounts and linking devices
-1m3.72s   480.2  before load: signing in Test Accounts and linking devices
-53.72s   480.2  before load: signing in Test Accounts and linking devices
-43.72s   480.2  before load: signing in Test Accounts and linking devices
-33.72s   480.2  before load: signing in Test Accounts and linking devices
-23.72s   480.2  before load: signing in Test Accounts and linking devices
-13.72s   480.2  before load: signing in Test Accounts and linking devices
 -3.72s   480.2  before load: signing in Test Accounts and linking devices
  -30ms   480.2  before load: signing in Test Accounts and linking devices
  -20ms   480.2  before load: signing in the administrator
  -10ms   479.3  before load: waiting for the first Market Snapshot
     0s   479.3  before load: finding the items the Market Snapshot holds
     6s   480.8       16s   481.6       26s   481.8       36s   482.3
    46s   482.3       56s   483.9      1m6s   483.8     1m16s   483.9
  1m26s   483.9     1m36s   484.3     1m46s   484.3     1m56s   484.3
   2m6s   484.4     2m16s   484.9     2m26s   485.1     2m36s   485.2
  2m46s   485.2     2m56s   485.8      3m6s   486.1     3m16s   486.5
  3m26s   486.6     3m36s   486.8     3m46s   487.3     3m56s   487.4
   4m6s   488.0     4m16s   487.9     4m26s   488.0     4m36s   488.4
  4m46s   488.4     4m56s   488.5      5m6s   490.1     5m16s   490.0
  5m26s   491.8     5m36s   494.9     5m46s   495.7     5m56s   495.9
   6m6s   499.1     6m16s   489.3     6m26s   489.6     6m36s   491.5
  6m46s   492.2     6m56s   492.2      7m6s   492.2     7m16s   496.4
  7m26s   494.6     7m36s   495.3     7m46s   498.1     7m56s   498.1
   8m6s   498.2     8m16s   498.2     8m26s   488.2     8m36s   489.0
  8m46s   491.6     8m56s   494.0      9m6s   497.0     9m16s   498.0
  9m26s   498.0     9m36s   498.0     9m46s   502.1     9m56s   504.4
  10m6s   504.4    10m16s   504.4    10m26s   496.4    10m36s   496.4
 10m46s   496.4    10m56s   496.5     11m6s   496.5    11m16s   496.6
 11m26s   496.8    11m36s   497.5    11m46s   497.5    11m56s   497.5
  12m6s   497.5    12m16s   497.5    12m26s   497.5    12m36s   497.5
 12m46s   497.5    12m56s   497.5     13m6s   497.5    13m16s   497.5
 13m26s   497.5    13m36s   497.5    13m46s   497.5    13m56s   497.5
  14m6s   497.5    14m16s   497.5    14m26s   497.5    14m36s   497.5
 14m46s   497.5    14m56s   497.5
```

Latency and status codes by phase and request (0 is no response):

| Phase | Request | Requests | p95 latency | Statuses |
|---|---|---|---|---|
| warm-up | decision | 45 | 18.7 ms | 200 x45 |
| warm-up | evidence | 25 | 35.0 ms | 200 x25 |
| warm-up | last-buy | 983 | 33.5 ms | 200 x983 |
| warm-up | quote | 1050 | 32.6 ms | 200 x1050 |
| warm-up | recommendation | 193 | 59.9 ms | 200 x193 |
| warm-up | slot-change | 50 | 22.0 ms | 200 x50 |
| warm-up | slots | 808 | 3.0 ms | 200 x808 |
| warm-up | tax-config | 125 | 25.9 ms | 200 x125 |
| resilience | evidence | 25 | 28.2 ms | 200 x25 |
| resilience | quote | 1000 | 66.6 ms | 200 x1000 |
| resilience | recommendation | 7513 | 62.4 ms | 200 x6012, 429 x1501 |
| resilience | tax-config | 125 | 67.2 ms | 200 x125 |
| recovery | decision | 50 | 27.3 ms | 200 x50 |
| recovery | evidence | 25 | 29.7 ms | 200 x25 |
| recovery | last-buy | 983 | 34.2 ms | 200 x983 |
| recovery | quote | 1050 | 25.7 ms | 200 x1050 |
| recovery | recommendation | 188 | 65.2 ms | 200 x188 |
| recovery | slot-change | 50 | 27.2 ms | 200 x50 |
| recovery | slots | 808 | 2.8 ms | 200 x808 |
| recovery | tax-config | 125 | 26.0 ms | 200 x125 |

### Resilience gates (not a latency benchmark): PASS

| Gate | Threshold | Observed | Verdict |
|---|---|---|---|
| Quote quota admits intended Plugin traffic | 0 Quote 429s | 0 of 1000 Quotes refused | PASS |
| intended requests succeed | all 200; Recommendation 429 allowed during resilience | 0 of 7721 unexpected statuses | PASS |
| on-demand Quote burst and refill | 90/min, burst 30; intended Quote 200 | 30 admitted before refusal at 45ms (want 30, Retry-After "1"); 45 admitted before refusal at 10.08s (want 45); intended 200 | PASS |
| Recommendation 429 behavior | 429 with Retry-After; 60/min, burst 24 | 1501 refused; 0 malformed, 0 refused within the allowance, 0 indeterminate refusals after missing responses, 0 admitted past it | PASS |
| bounded resident plus swapped memory | <= 512 MiB | 504.4 MiB (504.4 MiB resident + unknown swapped); swapped memory unknown, judged on resident memory alone | PASS |
| unexpected 5xx and database-busy errors | 0 | 0 5xx, 0 busy | PASS |
| no journal corruption | PRAGMA integrity_check = ok | ok | PASS |
| recovery to representative latency | <= 250 ms p95 | 35.5 ms over 3279 requests | PASS |

### Not measured

- swapped memory: the host does not report a process's swapped memory, so the memory gates judged resident memory alone

The fake Wiki counts a pipeline only when the wiki client's five-minute cache misses, so a tick it answered from cache is a completed cycle with no counted pipeline; that can undercount pipelines but never invents an Account-triggered one.
