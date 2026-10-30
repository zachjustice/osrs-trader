## Load rehearsal 2026-10-30T21:26:42Z

### Server host

| | |
|---|---|
| OS | Ubuntu 26.04.1 LTS (Linux 7.0.0-34-generic #34-Ubuntu SMP PREEMPT_DYNAMIC Wed Sep  2 14:34:54 UTC 2026 aarch64) |
| CPU | unknown |
| Logical CPUs | 1 |
| Memory | 0.9 GiB |
| Disk | /dev/vda1 on /, 28 GiB, rotational |

### Run

- Deployment: `tools/qa` compiled HTTPS `flip web` (/Users/zach/vm464/src469/onecpu/flip) at https://127.0.0.1:42659, fake Wiki
- 25 active Test Accounts with Paid access, two Linked devices each, one active; one loopback source address per Account; set up through production routes in 29s
- Scheduler interval 300s; Quote pool 47 items outside the Market Snapshot; 1059 admitted items mark full pipelines
- Representative: one interaction per Account every 30s (recommendation, quote, last-buy, decision, slot-change); 10 requests/s sustained; 50-request bursts every 1m0s; 8-item cold Quote burst then refreshes every 1m0s; tax config every 1m0s, evidence every 5m0s on UTC boundaries, idle Recommendations every 10m0s
- Resilience: every Account sends 30 Recommendations every 30s (60/min) beside its intended Plugin traffic; Account bursts are staggered
- Phases: warm-up 5m0s; resilience 5m0s; recovery 5m0s;

### Measures

| Measure | Value |
|---|---|
| p95 latency, soak, normal | 0.0 ms (0 requests) |
| p95 latency, soak, during scheduler cycle or backup | 0.0 ms (0 requests) |
| p95 latency, warm-up | 89.2 ms (3278 requests) |
| p95 latency, resilience | 146.4 ms (8663 requests) |
| p95 latency, recovery | 80.9 ms (3278 requests) |
| Peak resident plus swapped memory during setup | 442.3 MiB (190.9 MiB resident + 251.5 MiB swapped) (waiting for the first Market Snapshot) |
| Peak resident plus swapped memory under load | 310.0 MiB (245.3 MiB resident + 64.7 MiB swapped) |
| Soak resident plus swapped memory, first -> last | 0.0 MiB -> 0.0 MiB (+0.0%) |
| Scheduler cycles completed | 3; timed durations 8.2s 15.1s 8.5s; gaps 5m6.7s 4m53.2s |
| Full market pipelines at the fake Wiki | 1 (0 not explained by a scheduler cycle) |
| Fake Wiki requests | /1h 6, /latest 8, /mapping 1, /timeseries 3279 |
| Database-busy lines in the server log | 0 |
| Journal integrity after resilience | ok |

Scheduler cycle stages from the server log, in order:

```
[server] 2026/10/30 17:27:11 flip web: market pass scored in 28.933s: bulk fetch 38ms, prefilter history 8.786s, prefilter 1059 of 4674 items 180ms, timeseries fetch 13.824s, series 1.675s, score 240m 2.202s, score 480m 2.228s
[server] 2026/10/30 17:31:50 flip web: market pass scored in 8.204s: bulk fetch 45ms, prefilter history 2.431s, prefilter 1059 of 4674 items 62ms, timeseries fetch 616ms, series 611ms, score 240m 2.181s, score 480m 2.257s
[server] 2026/10/30 17:36:57 flip web: market pass scored in 15.058s: bulk fetch 69ms, prefilter history 2.547s, prefilter 1059 of 4674 items 95ms, timeseries fetch 4.7s, series 2.436s, score 240m 2.792s, score 480m 2.418s
[server] 2026/10/30 17:41:50 flip web: market pass scored in 8.492s: bulk fetch 49ms, prefilter history 2.464s, prefilter 1058 of 4674 items 90ms, timeseries fetch 734ms, series 624ms, score 240m 2.245s, score 480m 2.284s
```

Resident plus swapped memory over time (MiB), from load start; setup samples come before it:

```
-29.33s    43.0  before load: creating Test Accounts
-19.76s   206.2  before load: creating Test Accounts
-19.33s   242.2  before load: signing in Test Accounts and linking devices
-11.27s   431.8  before load: signing in Test Accounts and linking devices
-11.24s   432.8  before load: signing in the administrator
 -9.33s   442.3  before load: waiting for the first Market Snapshot
  -10ms   168.1  before load: waiting for the first Market Snapshot
     0s   168.1  before load: finding the items the Market Snapshot holds
     1s   131.0       11s    95.9       21s   100.8       31s   105.4
    41s   104.8       51s   107.0      1m1s   109.7     1m11s   109.2
  1m21s   110.5     1m31s   111.2     1m41s   113.0     1m51s   112.4
   2m1s   109.0     2m11s   109.5     2m21s   109.7     2m31s   112.3
  2m41s   112.3     2m51s   112.1      3m1s   111.9     3m11s   111.9
  3m21s   112.3     3m31s   109.8     3m41s   109.9     3m51s   110.0
   4m1s   109.5     4m11s   109.9     4m21s   110.2     4m31s   126.0
  4m41s   208.0     4m51s   113.1      5m1s   124.2     5m11s   120.7
  5m21s   131.4     5m31s   139.7     5m41s   144.2     5m51s   147.6
   6m1s   144.4     6m11s   138.7     6m21s   139.3     6m31s   143.8
  6m41s   142.4     6m51s   142.7      7m1s   141.9     7m11s   143.2
  7m21s   144.4     7m31s   143.3     7m41s   143.5     7m51s   144.7
   8m1s   141.7     8m11s   143.2     8m21s   143.5     8m31s   145.0
  8m41s   141.7     8m51s   141.1      9m1s   139.4     9m11s   140.0
  9m21s   140.5     9m31s   147.4     9m41s   310.0     9m51s   138.1
  10m1s   149.0    10m11s   144.6    10m21s   143.3    10m31s   148.9
 10m41s   147.2    10m51s   148.0     11m1s   148.0    11m11s   147.5
 11m21s   134.7    11m31s   133.7    11m41s   119.5    11m51s   122.5
  12m1s   122.6    12m11s   122.9    12m21s   123.6    12m31s   126.1
 12m41s   126.1    12m51s   126.3     13m1s   125.3    13m11s   125.2
 13m21s   125.2    13m31s   127.0    13m41s   127.0    13m51s   127.0
  14m1s   125.9    14m11s   126.4    14m21s   127.4    14m31s   143.7
 14m41s   243.1    14m51s   120.4
```

Latency and status codes by phase and request (0 is no response):

| Phase | Request | Requests | p95 latency | Statuses |
|---|---|---|---|---|
| warm-up | decision | 45 | 66.4 ms | 200 x45 |
| warm-up | evidence | 25 | 48.2 ms | 200 x25 |
| warm-up | last-buy | 983 | 83.8 ms | 200 x983 |
| warm-up | quote | 1050 | 103.7 ms | 200 x1050 |
| warm-up | recommendation | 193 | 140.6 ms | 200 x193 |
| warm-up | slot-change | 50 | 97.1 ms | 200 x50 |
| warm-up | slots | 807 | 6.7 ms | 200 x807 |
| warm-up | tax-config | 125 | 50.1 ms | 200 x125 |
| resilience | evidence | 25 | 66.9 ms | 200 x25 |
| resilience | quote | 1000 | 153.4 ms | 200 x1000 |
| resilience | recommendation | 7513 | 146.1 ms | 200 x6012, 429 x1501 |
| resilience | tax-config | 125 | 110.6 ms | 200 x125 |
| recovery | decision | 50 | 97.2 ms | 200 x50 |
| recovery | evidence | 25 | 45.2 ms | 200 x25 |
| recovery | last-buy | 983 | 55.9 ms | 200 x983 |
| recovery | quote | 1050 | 82.5 ms | 200 x1050 |
| recovery | recommendation | 188 | 138.1 ms | 200 x188 |
| recovery | slot-change | 50 | 42.5 ms | 200 x50 |
| recovery | slots | 807 | 6.0 ms | 200 x807 |
| recovery | tax-config | 125 | 33.5 ms | 200 x125 |

### Resilience gates (not a latency benchmark): PASS

| Gate | Threshold | Observed | Verdict |
|---|---|---|---|
| Quote quota admits intended Plugin traffic | 0 Quote 429s | 0 of 1000 Quotes refused | PASS |
| intended requests succeed | all 200; Recommendation 429 allowed during resilience | 0 of 7719 unexpected statuses | PASS |
| on-demand Quote burst and refill | 90/min, burst 30; intended Quote 200 | 30 admitted before refusal at 101ms (want 30, Retry-After "1"); 45 admitted before refusal at 10.141s (want 45); intended 200 | PASS |
| Recommendation 429 behavior | 429 with Retry-After; 60/min, burst 24 | 1501 refused; 0 malformed, 0 refused within the allowance, 0 indeterminate refusals after missing responses, 0 admitted past it | PASS |
| bounded resident plus swapped memory | <= 512 MiB | 310.0 MiB (245.3 MiB resident + 64.7 MiB swapped) | PASS |
| unexpected 5xx and database-busy errors | 0 | 0 5xx, 0 busy | PASS |
| no journal corruption | PRAGMA integrity_check = ok | ok | PASS |
| recovery to representative latency | <= 250 ms p95 | 80.9 ms over 3278 requests | PASS |

### Not measured

Every listed measure was taken.

The fake Wiki counts a pipeline only when the wiki client's five-minute cache misses, so a tick it answered from cache is a completed cycle with no counted pipeline; that can undercount pipelines but never invents an Account-triggered one.
