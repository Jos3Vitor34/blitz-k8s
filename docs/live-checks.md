# Live check results

Raw output of the live checks on a local Kind cluster (Kubernetes v1.37.0, 1 control-plane and 2 workers, Intel Core Ultra 9 275HX), run on 2026-12-29. Anyone can repeat them with the commands shown; timings vary with the machine.

## Load test shown in the README

```text
$ make load LOAD_ARGS="--rps 40 --duration 2m --simulations 20000 --concurrency 32 --keepalive=false"
blitz-loadgen report
====================
Target         POST http://blitz-engine/api/v1/simulate
Payload        simulations=20000 upset_factor=0.15 chaos_ms=0
Concurrency    32 workers
Keep-alive     off
Duration       1m59.99s (planned 2m0s)
Requests       4405
Achieved RPS   36.71 (target 40.00)
Success (2xx)  4405 (100.00%)
Errors         0 (0.00%)  [4xx=0 5xx=0 transport=0 other=0]

Latency (ms)
  min   p50    p95      p99      max      mean
  9.65  11.03  1408.53  1986.52  2707.78  245.69

Status codes
  200  4405

Traffic split by X-App-Version
  v1-stable  4405  100.00%  ########################################
```

The overall p95 includes the first seconds, when a single pod receives all the traffic. Grafana calculates it over a short window, so it shows the drop as the new pods start.

## Autoscaling

`MIN_SCALE_OUT=4` makes the check wait for all 5 pods; by default it passes as soon as there is more than 1.

```text
$ MIN_SCALE_OUT=4 make verify-hpa
waiting for a 1-replica baseline
t=   0s  replicas=1  desired=1  cpu=1%
load started: pod blitz-loadgen-hpa-1798578158-768, 40 rps x 20000 simulations
t=   0s  replicas=1  desired=1  cpu=1%
t=   5s  replicas=1  desired=1  cpu=1%
t=  11s  replicas=1  desired=1  cpu=1%
t=  16s  replicas=1  desired=1  cpu=1%
t=  21s  replicas=1  desired=1  cpu=1%
t=  26s  replicas=1  desired=3  cpu=455%
t=  31s  replicas=1  desired=3  cpu=455%
t=  37s  replicas=1  desired=3  cpu=455%
t=  42s  replicas=3  desired=5  cpu=455%
t=  47s  replicas=3  desired=5  cpu=455%
t=  52s  replicas=3  desired=5  cpu=455%
t=  57s  replicas=5  desired=5  cpu=168%
PASS scale-out: replicas above 4
load stopped; waiting for scale-down (stabilization window 60s)
t=  58s  replicas=5  desired=5  cpu=168%
t=  63s  replicas=5  desired=5  cpu=168%
t=  68s  replicas=5  desired=5  cpu=168%
t=  73s  replicas=5  desired=5  cpu=125%
t=  78s  replicas=5  desired=5  cpu=125%
t=  84s  replicas=5  desired=5  cpu=125%
t=  89s  replicas=5  desired=5  cpu=58%
t=  94s  replicas=5  desired=5  cpu=58%
t=  99s  replicas=5  desired=5  cpu=58%
t= 104s  replicas=5  desired=5  cpu=1%
t= 110s  replicas=5  desired=5  cpu=1%
t= 115s  replicas=5  desired=5  cpu=1%
t= 120s  replicas=5  desired=5  cpu=1%
t= 125s  replicas=5  desired=5  cpu=1%
t= 130s  replicas=5  desired=5  cpu=1%
t= 136s  replicas=5  desired=5  cpu=1%
t= 141s  replicas=5  desired=5  cpu=1%
t= 146s  replicas=5  desired=1  cpu=1%
t= 151s  replicas=5  desired=1  cpu=1%
t= 156s  replicas=5  desired=1  cpu=1%
t= 162s  replicas=1  desired=1  cpu=1%
PASS scale-down: back to 1 replica
VERIFY-HPA OK
```

## Canary 90/10

```text
$ make verify-canary
endpoints ready: 10/10
blitz-loadgen report
====================
Target         POST http://blitz-engine/api/v1/simulate
Payload        simulations=1000 upset_factor=0.15 chaos_ms=0
Concurrency    16 workers
Keep-alive     off
Duration       1m0s (planned 1m0s)
Requests       3015
Achieved RPS   50.25 (target 50.00)
Success (2xx)  3015 (100.00%)
Errors         0 (0.00%)  [4xx=0 5xx=0 transport=0 other=0]

Latency (ms)
  min   p50   p95   p99   max   mean
  1.24  1.93  2.73  3.42  5.76  2.01

Status codes
  200  3015

Traffic split by X-App-Version
  v1-stable  2680   88.89%  ####################################
  v2-canary  335    11.11%  ####
PASS canary share 11.11% within [6%, 14%]
VERIFY-CANARY OK
```

Each new connection goes to one of the 10 pods at random, so the canary's share varies around 10% between runs. The check accepts 6% to 14%.
