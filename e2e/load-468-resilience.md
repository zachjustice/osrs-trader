## Load rehearsal 2026-10-30T20:34:12Z

### Server host

| | |
|---|---|
| OS | Ubuntu 26.04.1 LTS (Linux 7.0.0-34-generic #34-Ubuntu SMP PREEMPT_DYNAMIC Wed Sep  2 14:34:54 UTC 2026 aarch64) |
| CPU | unknown |
| Logical CPUs | 1 |
| Memory | 0.9 GiB |
| Disk | /dev/vda1 on /, 28 GiB, rotational |

### Run

- Deployment: `tools/qa` compiled HTTPS `flip web` (/Users/zach/vm464/src468/onecpu/flip) at https://127.0.0.1:44257, fake Wiki
- 25 active Test Accounts with Paid access, two Linked devices each, one active; one loopback source address per Account; set up through production routes in 23s
- Scheduler interval 300s; Quote pool 47 items outside the Market Snapshot; 1059 admitted items mark full pipelines
- Representative: one interaction per Account every 30s (recommendation, quote, last-buy, decision, slot-change); 10 requests/s sustained; 50-request bursts every 1m0s; 8-item cold Quote burst then refreshes every 1m0s; tax config every 1m0s, evidence every 5m0s on UTC boundaries, idle Recommendations every 10m0s
- Resilience: every Account sends 30 Recommendations every 30s (60/min) beside its intended Plugin traffic; Account bursts are staggered
- Phases: warm-up 5m0s; resilience 5m0s; recovery 5m0s;

### Measures

| Measure | Value |
|---|---|
| p95 latency, soak, normal | 0.0 ms (0 requests) |
| p95 latency, soak, during scheduler cycle or backup | 0.0 ms (0 requests) |
| p95 latency, warm-up | 86.0 ms (3288 requests) |
| p95 latency, resilience | 135.7 ms (8663 requests) |
| p95 latency, recovery | 80.6 ms (3288 requests) |
| Peak resident plus swapped memory during setup | 442.9 MiB (404.4 MiB resident + 38.4 MiB swapped) (signing in Test Accounts and linking devices) |
| Peak resident plus swapped memory under load | 343.5 MiB (260.1 MiB resident + 83.5 MiB swapped) |
| Soak resident plus swapped memory, first -> last | 0.0 MiB -> 0.0 MiB (+0.0%) |
| Scheduler cycles completed | 3; timed durations 8.2s 15.3s 8.4s; gaps 5m7.1s 4m53.2s |
| Full market pipelines at the fake Wiki | 1 (0 not explained by a scheduler cycle) |
| Fake Wiki requests | /1h 5, /latest 8, /mapping 1, /timeseries 3278 |
| Database-busy lines in the server log | 0 |
| Journal integrity after resilience | ok |

Scheduler cycle stages from the server log, in order:

```
[server] 2026/10/30 16:34:35 flip web: market pass scored in 23.208s: bulk fetch 29ms, prefilter history 5.133s, prefilter 1059 of 4674 items 137ms, timeseries fetch 12.309s, series 1.172s, score 240m 2.209s, score 480m 2.218s
[server] 2026/10/30 16:39:20 flip web: market pass scored in 8.216s: bulk fetch 36ms, prefilter history 2.319s, prefilter 1059 of 4674 items 93ms, timeseries fetch 686ms, series 606ms, score 240m 2.214s, score 480m 2.262s
[server] 2026/10/30 16:44:27 flip web: market pass scored in 15.281s: bulk fetch 70ms, prefilter history 2.566s, prefilter 1058 of 4674 items 89ms, timeseries fetch 4.538s, series 2.705s, score 240m 2.909s, score 480m 2.404s
[server] 2026/10/30 16:49:20 flip web: market pass scored in 8.439s: bulk fetch 46ms, prefilter history 2.362s, prefilter 1058 of 4674 items 80ms, timeseries fetch 732ms, series 588ms, score 240m 2.363s, score 480m 2.268s
```

Resident plus swapped memory over time (MiB), from load start; setup samples come before it:

```
-23.37s    34.6  before load: creating Test Accounts
 -17.7s   207.4  before load: creating Test Accounts
-13.37s   442.9  before load: signing in Test Accounts and linking devices
-10.26s   423.0  before load: signing in Test Accounts and linking devices
-10.24s   423.0  before load: signing in the administrator
 -3.37s   140.7  before load: waiting for the first Market Snapshot
  -10ms   172.3  before load: waiting for the first Market Snapshot
     0s   172.3  before load: finding the items the Market Snapshot holds
     7s    98.9       17s    96.6       27s   100.0       37s   106.4
    47s   107.1       57s   111.0      1m7s   111.1     1m17s   112.8
  1m27s   112.8     1m37s   114.6     1m47s   114.1     1m57s   108.5
   2m7s   112.3     2m17s   112.8     2m27s   112.7     2m37s   113.2
  2m47s   112.9     2m57s   112.7      3m7s   112.9     3m17s   113.0
  3m27s   113.2     3m37s   115.3     3m47s   115.5     3m57s   115.5
   4m7s   117.0     4m17s   117.3     4m27s   116.9     4m37s   121.9
  4m47s   220.5     4m57s   114.0      5m7s   123.7     5m17s   131.6
  5m27s   138.6     5m37s   144.0     5m47s   150.3     5m57s   148.4
   6m7s   145.5     6m17s   145.6     6m27s   146.8     6m37s   146.6
  6m47s   147.4     6m57s   146.9      7m7s   147.4     7m17s   147.9
  7m27s   147.5     7m37s   147.9     7m47s   147.0     7m57s   147.0
   8m7s   145.1     8m17s   145.5     8m27s   145.5     8m37s   144.7
  8m47s   145.3     8m57s   146.0      9m7s   145.1     9m17s   145.6
  9m27s   145.4     9m37s   151.2     9m47s   343.5     9m57s   146.1
  10m7s   147.8    10m17s   147.8    10m27s   147.9    10m37s   147.9
 10m47s   141.2    10m57s   141.8     11m7s   141.7    11m17s   142.0
 11m27s   142.4    11m37s   136.1    11m47s   131.6    11m57s   133.6
  12m7s   134.5    12m17s   134.8    12m27s   135.7    12m37s   138.2
 12m47s   138.8    12m57s   139.4     13m7s   138.4    13m17s   138.4
 13m27s   126.9    13m37s   128.0    13m47s   123.9    13m57s   125.8
  14m7s   126.7    14m17s   128.3    14m27s   128.4    14m37s   135.5
 14m47s   123.2    14m57s   117.7
```

Latency and status codes by phase and request (0 is no response):

| Phase | Request | Requests | p95 latency | Statuses |
|---|---|---|---|---|
| warm-up | decision | 45 | 80.7 ms | 200 x45 |
| warm-up | evidence | 25 | 7.3 ms | 200 x25 |
| warm-up | last-buy | 988 | 71.9 ms | 200 x988 |
| warm-up | quote | 1050 | 98.6 ms | 200 x1050 |
| warm-up | recommendation | 193 | 133.5 ms | 200 x193 |
| warm-up | slot-change | 50 | 101.9 ms | 200 x50 |
| warm-up | slots | 812 | 5.8 ms | 200 x812 |
| warm-up | tax-config | 125 | 40.3 ms | 200 x125 |
| resilience | evidence | 25 | 15.7 ms | 200 x25 |
| resilience | quote | 1000 | 134.9 ms | 200 x1000 |
| resilience | recommendation | 7513 | 136.7 ms | 200 x6012, 429 x1501 |
| resilience | tax-config | 125 | 106.9 ms | 200 x125 |
| recovery | decision | 50 | 65.4 ms | 200 x50 |
| recovery | evidence | 25 | 36.4 ms | 200 x25 |
| recovery | last-buy | 988 | 52.6 ms | 200 x988 |
| recovery | quote | 1050 | 58.2 ms | 200 x1050 |
| recovery | recommendation | 188 | 149.5 ms | 200 x188 |
| recovery | slot-change | 50 | 51.0 ms | 200 x50 |
| recovery | slots | 812 | 6.0 ms | 200 x812 |
| recovery | tax-config | 125 | 32.2 ms | 200 x125 |

### Resilience gates (not a latency benchmark): PASS

| Gate | Threshold | Observed | Verdict |
|---|---|---|---|
| Quote quota admits intended Plugin traffic | 0 Quote 429s | 0 of 1000 Quotes refused | PASS |
| intended requests succeed | all 200; Recommendation 429 allowed during resilience | 0 of 7739 unexpected statuses | PASS |
| on-demand Quote burst and refill | 90/min, burst 30; intended Quote 200 | 30 admitted before refusal at 102ms (want 30, Retry-After "1"); 45 admitted before refusal at 10.146s (want 45); intended 200 | PASS |
| Recommendation 429 behavior | 429 with Retry-After; 60/min, burst 24 | 1501 refused; 0 malformed, 0 refused within the allowance, 0 indeterminate refusals after missing responses, 0 admitted past it | PASS |
| bounded resident plus swapped memory | <= 512 MiB | 343.5 MiB (260.1 MiB resident + 83.5 MiB swapped) | PASS |
| unexpected 5xx and database-busy errors | 0 | 0 5xx, 0 busy | PASS |
| no journal corruption | PRAGMA integrity_check = ok | ok | PASS |
| recovery to representative latency | <= 250 ms p95 | 80.6 ms over 3288 requests | PASS |

### Not measured

Every listed measure was taken.

The fake Wiki counts a pipeline only when the wiki client's five-minute cache misses, so a tick it answered from cache is a completed cycle with no counted pipeline; that can undercount pipelines but never invents an Account-triggered one.
