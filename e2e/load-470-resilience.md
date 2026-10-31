## Load rehearsal 2026-10-31T02:09:54Z

### Server host

| | |
|---|---|
| OS | Ubuntu 26.04.1 LTS (Linux 7.0.0-34-generic #34-Ubuntu SMP PREEMPT_DYNAMIC Wed Sep  2 14:34:54 UTC 2026 aarch64) |
| CPU | unknown |
| Logical CPUs | 1 |
| Memory | 0.9 GiB |
| Disk | /dev/vda1 on /, 28 GiB, rotational |

### Run

- Deployment: `tools/qa` compiled HTTPS `flip web` (/Users/zach/vm464/src470/onecpu/flip) at https://127.0.0.1:39711, fake Wiki
- 25 active Test Accounts with Paid access, two Linked devices each, one active; one loopback source address per Account; set up through production routes in 29s
- Scheduler interval 300s; Quote pool 44 items outside the Market Snapshot; 1062 admitted items mark full pipelines
- Representative: one interaction per Account every 30s (recommendation, quote, last-buy, decision, slot-change); 10 requests/s sustained; 50-request bursts every 1m0s; 8-item cold Quote burst then refreshes every 1m0s; tax config every 1m0s, evidence every 5m0s on UTC boundaries, idle Recommendations every 10m0s
- Resilience: every Account sends 30 Recommendations every 30s (60/min) beside its intended Plugin traffic; Account bursts are staggered
- Phases: warm-up 5m0s; resilience 5m0s; recovery 5m0s;

### Measures

| Measure | Value |
|---|---|
| p95 latency, soak, normal | 0.0 ms (0 requests) |
| p95 latency, soak, during scheduler cycle or backup | 0.0 ms (0 requests) |
| p95 latency, warm-up | 81.1 ms (3278 requests) |
| p95 latency, resilience | 135.3 ms (8663 requests) |
| p95 latency, recovery | 85.1 ms (3278 requests) |
| Peak resident plus swapped memory during setup | 439.6 MiB (433.6 MiB resident + 6.0 MiB swapped) (signing in Test Accounts and linking devices) |
| Peak resident plus swapped memory under load | 253.2 MiB (216.0 MiB resident + 37.3 MiB swapped) |
| Soak resident plus swapped memory, first -> last | 0.0 MiB -> 0.0 MiB (+0.0%) |
| Scheduler cycles completed | 3; timed durations 6.8s 12.4s 6.7s; gaps 5m5.6s 4m54.3s |
| Full market pipelines at the fake Wiki | 1 (0 not explained by a scheduler cycle) |
| Fake Wiki requests | /1h 6, /latest 8, /mapping 1, /timeseries 3285 |
| Database-busy lines in the server log | 0 |
| Journal integrity after resilience | ok |

Scheduler cycle stages from the server log, in order:

```
[server] 2026/10/30 22:10:23 flip web: market pass scored in 29.472s: bulk fetch 36ms, prefilter history 10.551s, prefilter 1062 of 4674 items 136ms, timeseries fetch 10.237s, series 2.494s, score 240m 3.696s, score 480m 2.321s
[server] 2026/10/30 22:15:01 flip web: market pass scored in 6.842s: bulk fetch 21ms, prefilter history 702ms, prefilter 1061 of 4674 items 83ms, timeseries fetch 894ms, series 634ms, score 240m 2.195s, score 480m 2.312s
[server] 2026/10/30 22:20:06 flip web: market pass scored in 12.436s: bulk fetch 26ms, prefilter history 648ms, prefilter 1059 of 4674 items 105ms, timeseries fetch 4.19s, series 2.418s, score 240m 2.625s, score 480m 2.425s
[server] 2026/10/30 22:25:01 flip web: market pass scored in 6.739s: bulk fetch 21ms, prefilter history 598ms, prefilter 1059 of 4674 items 100ms, timeseries fetch 906ms, series 603ms, score 240m 2.17s, score 480m 2.341s
```

Resident plus swapped memory over time (MiB), from load start; setup samples come before it:

```
-29.41s    44.1  before load: creating Test Accounts
-23.93s    44.4  before load: creating Test Accounts
-19.41s   439.6  before load: signing in Test Accounts and linking devices
-17.89s   336.2  before load: signing in Test Accounts and linking devices
-17.89s   336.2  before load: signing in the administrator
 -9.41s   168.5  before load: waiting for the first Market Snapshot
  -10ms   166.1  before load: waiting for the first Market Snapshot
     0s   166.1  before load: finding the items the Market Snapshot holds
     1s   183.7       11s    94.9       21s    98.2       31s   105.1
    41s   103.5       51s   103.3      1m1s   104.5     1m11s   106.0
  1m21s   106.2     1m31s   111.2     1m41s   110.5     1m51s   110.9
   2m1s   107.5     2m11s   107.6     2m21s   107.9     2m31s   108.1
  2m41s   108.3     2m51s   108.5      3m1s   108.5     3m11s   108.5
  3m21s   108.4     3m31s   108.5     3m41s   108.5     3m51s   108.5
   4m1s   110.3     4m11s   110.5     4m21s   111.1     4m31s   167.0
  4m41s   115.2     4m51s   112.6      5m1s   126.6     5m11s   120.7
  5m21s   137.0     5m31s   143.0     5m41s   145.7     5m51s   149.2
   6m1s   145.9     6m11s   142.3     6m21s   145.1     6m31s   145.3
  6m41s   145.3     6m51s   145.6      7m1s   145.6     7m11s   145.2
  7m21s   146.5     7m31s   145.2     7m41s   145.4     7m51s   144.9
   8m1s   143.9     8m11s   144.3     8m21s   144.2     8m31s   144.5
  8m41s   145.9     8m51s   145.0      9m1s   145.3     9m11s   144.8
  9m21s   143.7     9m31s   200.8     9m41s   253.2     9m51s   143.5
  10m1s   150.6    10m11s   151.4    10m21s   141.1    10m31s   140.8
 10m41s   141.2    10m51s   139.5     11m1s   133.1    11m11s   132.7
 11m21s   132.7    11m31s   128.6    11m41s   123.9    11m51s   125.0
  12m1s   125.0    12m11s   118.9    12m21s   119.1    12m31s   120.7
 12m41s   120.5    12m51s   120.5     13m1s   120.6    13m11s   120.7
 13m21s   121.0    13m31s   123.3    13m41s   120.9    13m51s   121.1
  14m1s   122.9    14m11s   123.4    14m21s   124.0    14m31s   187.5
 14m41s   124.1    14m51s   121.1
```

Latency and status codes by phase and request (0 is no response):

| Phase | Request | Requests | p95 latency | Statuses |
|---|---|---|---|---|
| warm-up | decision | 45 | 60.9 ms | 200 x45 |
| warm-up | evidence | 25 | 40.1 ms | 200 x25 |
| warm-up | last-buy | 983 | 59.8 ms | 200 x983 |
| warm-up | quote | 1050 | 96.9 ms | 200 x1050 |
| warm-up | recommendation | 193 | 125.8 ms | 200 x193 |
| warm-up | slot-change | 50 | 50.6 ms | 200 x50 |
| warm-up | slots | 807 | 6.4 ms | 200 x807 |
| warm-up | tax-config | 125 | 51.6 ms | 200 x125 |
| resilience | evidence | 25 | 189.7 ms | 200 x25 |
| resilience | quote | 1000 | 158.6 ms | 200 x1000 |
| resilience | recommendation | 7513 | 132.8 ms | 200 x6012, 429 x1501 |
| resilience | tax-config | 125 | 104.1 ms | 200 x125 |
| recovery | decision | 50 | 70.8 ms | 200 x50 |
| recovery | evidence | 25 | 29.5 ms | 200 x25 |
| recovery | last-buy | 983 | 85.1 ms | 200 x983 |
| recovery | quote | 1050 | 85.2 ms | 200 x1050 |
| recovery | recommendation | 188 | 133.1 ms | 200 x188 |
| recovery | slot-change | 50 | 72.0 ms | 200 x50 |
| recovery | slots | 807 | 6.0 ms | 200 x807 |
| recovery | tax-config | 125 | 30.7 ms | 200 x125 |

### Resilience gates (not a latency benchmark): PASS

| Gate | Threshold | Observed | Verdict |
|---|---|---|---|
| Quote quota admits intended Plugin traffic | 0 Quote 429s | 0 of 1000 Quotes refused | PASS |
| intended requests succeed | all 200; Recommendation 429 allowed during resilience | 0 of 7719 unexpected statuses | PASS |
| on-demand Quote burst and refill | 90/min, burst 30; intended Quote 200 | 30 admitted before refusal at 106ms (want 30, Retry-After "1"); 45 admitted before refusal at 10.151s (want 45); intended 200 | PASS |
| Recommendation 429 behavior | 429 with Retry-After; 60/min, burst 24 | 1501 refused; 0 malformed, 0 refused within the allowance, 0 indeterminate refusals after missing responses, 0 admitted past it | PASS |
| bounded resident plus swapped memory | <= 512 MiB | 253.2 MiB (216.0 MiB resident + 37.3 MiB swapped) | PASS |
| unexpected 5xx and database-busy errors | 0 | 0 5xx, 0 busy | PASS |
| no journal corruption | PRAGMA integrity_check = ok | ok | PASS |
| recovery to representative latency | <= 250 ms p95 | 85.1 ms over 3278 requests | PASS |

### Not measured

Every listed measure was taken.

The fake Wiki counts a pipeline only when the wiki client's five-minute cache misses, so a tick it answered from cache is a completed cycle with no counted pipeline; that can undercount pipelines but never invents an Account-triggered one.
