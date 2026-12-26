"""tade-old vs tade (new) on macOS: startup, needs-you latency, idle CPU, busy CPU, memory. usage: macbench.py <binary> <idle seconds>"""
import sys, os, time, json, random, signal, statistics, subprocess, tempfile, shutil
sys.dont_write_bytecode = True
ROOT = '/tmp/tade-pr12'; os.environ['BH_BUILD'] = ROOT
import lib
from lib import Client
binname, idle = sys.argv[1], float(sys.argv[2])
random.seed(1)
e = lib.Env.__new__(lib.Env); e.tool = 'tade'; e.names = []; e.foreign = []; e.client = None
e.dir = tempfile.mkdtemp(prefix='b', dir=ROOT)
for d in ('h', 'th', 'tm', 'ctl', 'work', 'bin'): os.mkdir(f'{e.dir}/{d}')
shutil.copy(ROOT + '/claude', e.dir + '/bin/claude'); shutil.copy(f'{ROOT}/{binname}', e.dir + '/bin/tade')
for f in ('osascript', 'afplay', 'say'):  # no notification or sound on this Mac
    open(f'{e.dir}/bin/{f}', 'w').write('#!/bin/sh\nexit 0\n'); os.chmod(f'{e.dir}/bin/{f}', 0o755)
e.id = os.path.basename(e.dir); e.bin = e.dir + '/bin/tade'
e.env = {'HOME': e.dir + '/h', 'PATH': e.dir + '/bin:/opt/homebrew/bin:/usr/bin:/bin', 'TERM': 'xterm-256color', 'LANG': 'en_US.UTF-8',
         'SHELL': '/bin/bash', 'BENCH_ID': e.id, 'BENCH_CTL': e.dir + '/ctl', 'TADE_HOME': e.dir + '/th', 'TADE_SOCKET': 'tadebench',
         'TMUX_TMPDIR': e.dir + '/tm'}

def alive(p):
    try: os.kill(p, 0); return True
    except OSError: return False
def standins():
    out = {}
    for f in os.listdir(e.dir + '/ctl'):
        if alive(int(f)): out[int(f)] = open(f'{e.dir}/ctl/{f}').read().split('|')
    return out
e.standins = standins
def tmux(*a): return subprocess.run(['/opt/homebrew/bin/tmux', '-L', 'tadebench', *a], env=e.env, capture_output=True, text=True).stdout
def table():
    t = {}
    for l in subprocess.run(['ps', '-axo', 'pid=,ppid=,rss=,time=,command='], capture_output=True, text=True).stdout.splitlines():
        f = l.split(None, 4)
        m, s = f[3].rsplit(':', 1)
        mins = sum(int(x) * 60 ** i for i, x in enumerate(reversed(m.split(':'))))
        t[int(f[0])] = (int(f[1]), int(f[2]), mins * 60 + float(s), f[4] if len(f) > 4 else '')
    return t
def tool():
    t = table(); keep = {int(tmux('display-message', '-p', '#{pid}')), e.client.pid}
    while True:
        more = {p for p, v in t.items() if v[0] in keep and p not in keep}
        if not more: break
        keep |= more
    st = standins()
    return {p: t[p] for p in keep if p in t and p not in st}
def cpu(secs):
    a = tool(); t0 = time.monotonic(); time.sleep(secs); b = tool(); d = time.monotonic() - t0
    return round(100 * sum(b[p][2] - a[p][2] for p in a if p in b) / d, 2)
def footprint():
    tot = 0; per = {}
    for p, v in tool().items():
        o = subprocess.run(['footprint', '-p', str(p), '-f', 'bytes'], capture_output=True, text=True).stdout
        for l in o.splitlines():
            if 'Footprint:' in l:
                n = int(l.split('Footprint:')[1].split()[0]); tot += n; per[v[3][:40].replace(e.dir, '')] = round(n / 1e6, 1); break
    return round(tot / 1e6, 1), per
waiting = lambda t: any('◆ bot03' in l[:34] for l in t.split('\n'))
R = {'bin': binname, 'load': os.getloadavg()[0]}
try:
    e.start(); e.add_agents(5); e.run('show', 'bot01', '--focus'); time.sleep(4)
    e.client.close(); ts = []
    for _ in range(10):
        time.sleep(.5); c = Client([e.bin], e.env, e.dir + '/work'); t = c.wait(lambda s: 'bot03' in s, 10)
        ts.append((t - c.t0) * 1000 if t else None); c.close()
    R['startup_ms'] = [round(statistics.median(x for x in ts if x), 1), ts.count(None)]
    e.attach(); time.sleep(3); e.run('show', 'bot01', '--focus'); time.sleep(2)
    pid = [p for p, v in standins().items() if v[0] == 'bot03'][0]; ui = []
    for _ in range(10):
        time.sleep(random.random() * 1.5); since = e.client.mark(); t0 = time.monotonic(); os.kill(pid, signal.SIGUSR1)
        t = e.client.wait(waiting, 10, since); ui.append((t - t0) * 1000 if t else None)
        os.kill(pid, signal.SIGUSR2); assert e.client.wait(lambda s: not waiting(s), 10), 'did not clear'; time.sleep(2.5)
    ok = [x for x in ui if x]
    R['needs_you_ms'] = {'median': round(statistics.median(ok), 1), 'max': round(max(ok), 1), 'missed': ui.count(None)}
    e.add_agents_n = None
    for i in range(6, 51): e.run('new', 'claude', '--name', f'bot{i:02d}')
    e.run('show', 'bot01', '--focus'); time.sleep(15); R['agents'] = len(standins())
    R['idle_cpu_pct_50'] = cpu(idle); R['footprint_mb_50'] = footprint(); R['rss_mb_50'] = round(sum(v[1] for v in tool().values()) / 1024, 1)
    st = standins(); busy = [p for p, v in st.items() if v[0] <= 'bot20']
    for p in busy: os.kill(p, signal.SIGALRM)
    time.sleep(8); R['busy_cpu_pct_20of50'] = cpu(30)
    R['sessions'] = tmux('list-sessions', '-F', '#{session_name}').split()
finally:
    try: e.run('kill-server', check=False, timeout=10)
    except Exception: pass
    if e.client: e.client.close()
    time.sleep(.5)
    for p in standins(): os.kill(p, signal.SIGKILL)
    shutil.rmtree(e.dir, ignore_errors=True)
    print(json.dumps(R, ensure_ascii=False))
