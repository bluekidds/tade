# Measurements

`bash docs/bench/memory.sh` (Linux, a few minutes) builds the release binaries in a temp dir and measures them.

**The agents are stand-ins**: idle shell scripts named `claude`, on Linux. **Not included**: the memory and CPU of
real agents (usually far larger than everything below), the Mac app, and typing latency.

## Run of 2026-12-24

Machine: Ubuntu 24.04.5, Linux 6.18.44, x86-64, 4 CPUs (Intel Xeon @ 2.10 GHz), 15 GiB RAM, no swap, a cloud
virtual machine. tmux 3.4, Go 1.24.7, build flags as in `build.sh` (`CGO_ENABLED=0 -trimpath -ldflags "-s -w"`).

### Binary size, bytes

| target | tade | tade-net |
|---|---|---|
| darwin/arm64 | 3,995,810 | 7,800,994 |
| linux/amd64 | 4,206,776 | 8,130,744 |

### Memory, KB: median (min–max) of 3 fresh servers, 10 s after the last agent started, one 200×50 client attached

| agents | sidebar RSS | sidebar Pss | tmux server RSS | tmux server Pss |
|---|---|---|---|---|
| 0 | 6776 (6756–6816) | 6769 (6749–6809) | 4864 (4852–4876) | 2680 (2612–2690) |
| 5 | 7424 (7304–7560) | 7416 (7296–7552) | 4936 (4896–4944) | 2683 (2639–2707) |
| 20 | 8200 (8172–8280) | 8192 (8164–8272) | 5168 (5124–5204) | 2894 (2862–2908) |
| 50 | 8096 (7960–8132) | 8088 (7952–8124) | 5680 (5644–5744) | 3364 (3348–3410) |

- RSS is `VmRSS`; Pss (from `smaps_rollup`) counts shared pages only in part.
- No per-agent wrapper process remains: `tade _exec` replaces itself with the agent.
- The attached tmux client and the stage's placeholder pane (`tail -f /dev/null`) are not counted.
- The tmux server's figure includes the screens of the stand-ins, which hold almost nothing. Real agents fill the
  scrollback (limit 5000 lines per pane), so expect more.

### Idle CPU over 30 s with 50 agents, % of one core: median (min–max) of 3

| sidebar | tmux server | both |
|---|---|---|
| 4.46 (4.43–4.66) | 0.97 (0.93–1.00) | 5.40 (5.40–5.66) |

Counted: user and system time of both processes and of the child processes they waited for. The client that draws
the screen is not counted.
