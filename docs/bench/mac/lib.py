"""Benchmark helpers: isolated environment, 200x50 pty client with a minimal VT screen, /proc accounting."""
import os, pty, fcntl, termios, struct, threading, time, subprocess, tempfile, shutil, signal, json, codecs, unicodedata

ROWS, COLS = 50, 200
BUILD = os.environ.get('BH_BUILD') or open('/tmp/bh-builddir').read().strip()
# round 1 is in raw/, later rounds go elsewhere
RAW = os.path.dirname(os.path.abspath(__file__)) + '/' + os.environ.get('BH_RAW', 'raw2')
BINS = {'tade': BUILD + '/tade', 'herdr': '/tmp/herdrbin/herdr'}
HZ = 100


class Screen:
    def __init__(s):
        s.g = [[' '] * COLS for _ in range(ROWS)]
        s.x = s.y = 0; s.top, s.bot = 0, ROWS - 1; s.st = ''; s.seq = ''; s.saved = (0, 0)

    def text(s):
        return '\n'.join(''.join(r) for r in s.g)

    def _scroll(s, n=1, at=None):
        at = s.top if at is None else at
        for _ in range(abs(n)):
            if n > 0:
                del s.g[at]; s.g.insert(s.bot, [' '] * COLS)
            else:
                del s.g[s.bot]; s.g.insert(at, [' '] * COLS)

    def _lf(s):
        if s.y == s.bot: s._scroll(1)
        elif s.y < ROWS - 1: s.y += 1

    def feed(s, data):
        for c in data:
            st = s.st
            if st == 'e':
                s.st = ''
                if c == '[': s.st = 'c'; s.seq = ''
                elif c in ']P_^X': s.st = 's'
                elif c in '()*+#%': s.st = 'x'
                elif c == '7': s.saved = (s.x, s.y)
                elif c == '8': s.x, s.y = s.saved
                elif c == 'M':
                    if s.y == s.top: s._scroll(-1)
                    else: s.y = max(0, s.y - 1)
            elif st == 'x': s.st = ''
            elif st == 's':
                if c == '\x07': s.st = ''
                elif c == '\x1b': s.st = 'e'
            elif st == 'c':
                if '\x40' <= c <= '\x7e': s.st = ''; s._csi(c, s.seq)
                else: s.seq += c
            elif c == '\x1b': s.st = 'e'
            elif c == '\r': s.x = 0
            elif c == '\n': s._lf()
            elif c == '\b': s.x = max(0, s.x - 1)
            elif c >= ' ':
                if unicodedata.combining(c) or c in '\u200d\ufe0f': continue
                w = 2 if unicodedata.east_asian_width(c) in 'WF' else 1
                if s.x + w > COLS: s.x = 0; s._lf()
                s.g[s.y][s.x] = c
                if w == 2: s.g[s.y][s.x + 1] = ''
                s.x += w

    def _csi(s, f, seq):
        if seq[:1] in '?<>=' and seq: return
        try: a = [int(v or 0) for v in seq.split(';')]
        except ValueError: return
        n = max(1, a[0])
        if f in 'Hf':
            s.y = min(ROWS - 1, n - 1); s.x = min(COLS - 1, max(1, a[1] if len(a) > 1 else 1) - 1)
        elif f == 'A': s.y = max(0, s.y - n)
        elif f == 'B': s.y = min(ROWS - 1, s.y + n)
        elif f == 'C': s.x = min(COLS - 1, s.x + n)
        elif f == 'D': s.x = max(0, s.x - n)
        elif f == 'E': s.y = min(ROWS - 1, s.y + n); s.x = 0
        elif f == 'G' or f == '`': s.x = min(COLS - 1, n - 1)
        elif f == 'd': s.y = min(ROWS - 1, n - 1)
        elif f == 'K':
            m = a[0]; lo, hi = (s.x, COLS) if m == 0 else (0, s.x + 1) if m == 1 else (0, COLS)
            s.g[s.y][lo:hi] = [' '] * (hi - lo)
        elif f == 'J':
            m = a[0]
            if m == 0: s.g[s.y][s.x:] = [' '] * (COLS - s.x); rng = range(s.y + 1, ROWS)
            elif m == 1: s.g[s.y][:s.x + 1] = [' '] * (s.x + 1); rng = range(0, s.y)
            else: rng = range(ROWS)
            for i in rng: s.g[i] = [' '] * COLS
        elif f == 'X':
            hi = min(COLS, s.x + n); s.g[s.y][s.x:hi] = [' '] * (hi - s.x)
        elif f == 'P': del s.g[s.y][s.x:s.x + n]; s.g[s.y] += [' '] * (COLS - len(s.g[s.y]))
        elif f == '@': s.g[s.y][s.x:s.x] = [' '] * n; del s.g[s.y][COLS:]
        elif f == 'r':
            s.top = max(0, (a[0] or 1) - 1); s.bot = (a[1] if len(a) > 1 and a[1] else ROWS) - 1; s.x = s.y = 0
        elif f == 'L': s._scroll(-n, s.y)
        elif f == 'M': s._scroll(n, s.y)
        elif f == 'S': s._scroll(n)
        elif f == 'T': s._scroll(-n)


class Client:
    """A program in a 200x50 pty, drained by a thread."""
    def __init__(s, argv, env, cwd):
        s.screen = Screen(); s.lock = threading.Lock(); s.chunks = []; s.new = threading.Condition(s.lock)
        s.t0 = time.monotonic()
        pid, fd = pty.fork()
        if pid == 0:
            fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH', ROWS, COLS, 0, 0))
            os.chdir(cwd)
            os.execve(argv[0], argv, env)
        s.pid, s.fd = pid, fd
        s.th = threading.Thread(target=s._read, daemon=True); s.th.start()

    def _read(s):
        dec = codecs.getincrementaldecoder('utf-8')('replace')
        while True:
            try: b = os.read(s.fd, 65536)
            except OSError: break
            if not b: break
            t = time.monotonic()
            text = dec.decode(b)
            # answer "primary device attributes" (CSI c) like any real terminal does; herdr waits up to 250 ms for it
            if '\x1b[c' in text or '\x1b[0c' in text:
                os.write(s.fd, b'\x1b[?62;22c')
            with s.new:
                s.screen.feed(text); s.chunks.append((t, text)); s.new.notify_all()

    def send(s, data):
        os.write(s.fd, data.encode() if isinstance(data, str) else data)

    def text(s):
        with s.lock: return s.screen.text()

    def mark(s):
        with s.lock: return len(s.chunks)

    def wait(s, pred, timeout, since=None):
        """Time (monotonic) of the chunk after which pred(screen_text) held, else None."""
        end = time.monotonic() + timeout
        with s.new:
            while True:
                if (since is None or len(s.chunks) > since) and pred(s.screen.text()):
                    return s.chunks[-1][0]
                left = end - time.monotonic()
                if left <= 0: return None
                s.new.wait(min(left, 0.05))

    def wait_bytes(s, needle, since, timeout):
        end = time.monotonic() + timeout
        with s.new:
            i = since; acc = ''
            while True:
                while i < len(s.chunks):
                    acc = acc[-64:] + s.chunks[i][1]
                    if needle in acc: return s.chunks[i][0]
                    i += 1
                left = end - time.monotonic()
                if left <= 0: return None
                s.new.wait(left)

    def close(s):
        try: os.kill(s.pid, signal.SIGKILL)
        except ProcessLookupError: pass
        try: os.waitpid(s.pid, 0)
        except ChildProcessError: pass
        s.th.join(2)
        try: os.close(s.fd)
        except OSError: pass


class Env:
    """One fresh isolated installation of one tool."""
    def __init__(s, tool):
        s.tool = tool
        s.dir = tempfile.mkdtemp(prefix='bh-', dir='/tmp')
        for d in ('h', 'th', 'tm', 'ctl', 'work', 'bin'): os.mkdir(f'{s.dir}/{d}')
        shutil.copy(BUILD + '/claude', s.dir + '/bin/claude')
        os.symlink(BINS[tool], f'{s.dir}/bin/{tool}')
        s.id = os.path.basename(s.dir)
        s.env = {'HOME': s.dir + '/h', 'PATH': s.dir + '/bin:/usr/local/bin:/usr/bin:/bin', 'TERM': 'xterm-256color',
                 'LANG': 'C.UTF-8', 'SHELL': '/bin/bash', 'BENCH_ID': s.id, 'BENCH_CTL': s.dir + '/ctl',
                 'TADE_HOME': s.dir + '/th', 'TADE_SOCKET': 'tadebench', 'TMUX_TMPDIR': s.dir + '/tm'}
        s.bin = f'{s.dir}/bin/{tool}'
        s.client = None
        s.names = []
        s.foreign = []

    def run(s, *args, timeout=30, check=True):
        p = subprocess.run([s.bin, *args], env=s.env, cwd=s.dir + '/work', capture_output=True, text=True, timeout=timeout)
        if check and p.returncode:
            raise RuntimeError(f'{args}: {p.returncode} {p.stdout} {p.stderr}')
        return p.stdout

    def attach(s):
        s.client = Client([s.bin], s.env, s.dir + '/work')
        return s.client

    def start(s):
        """Start the server with an attached client; returns after the UI is up."""
        if s.tool == 'tade':
            s.attach()
            if not s.client.wait(lambda t: len(t.strip()) > 20, 10): raise RuntimeError('no tade UI')
            time.sleep(1.5)
        else:
            s.attach()
            time.sleep(2.5)
            s.first_screen = s.client.text()
            if 'continue' in s.first_screen.lower() or 'welcome' in s.first_screen.lower():
                s.onboard()

    def onboard(s):
        # first-run screen of herdr: continue with the defaults, then close the settings page it opens
        s.client.send('\r'); time.sleep(1.0); s.after_enter = s.client.text()
        s.client.send('\x1b'); time.sleep(1.0); s.after_esc = s.client.text()

    def add_agents(s, n):
        for i in range(1, n + 1):
            name = f'bot{i:02d}'
            if s.tool == 'tade':
                s.run('new', 'claude', '--name', name)
            else:
                if i == 1:
                    ws = json.loads(s.run('workspace', 'list'))['result']['workspaces']
                    if not ws:
                        s.run('workspace', 'create', '--cwd', s.dir + '/work', '--focus')
                    pane = json.loads(s.run('pane', 'list'))['result']['panes'][0]['pane_id']
                else:
                    pane = json.loads(s.run('tab', 'create', '--cwd', s.dir + '/work', '--no-focus'))['result']['root_pane']['pane_id']
                time.sleep(0.15)
                s.run('agent', 'start', name, '--kind', 'claude', '--pane', pane)
            s.names.append(name)
        end = time.monotonic() + 20
        while len(s.standins()) < n:
            if time.monotonic() > end: raise RuntimeError(f'only {len(s.standins())}/{n} stand-ins')
            time.sleep(0.1)

    def standins(s):
        out = {}
        for f in os.listdir(s.dir + '/ctl'):
            name, hp, tp = open(f'{s.dir}/ctl/{f}').read().split('|')
            if os.path.exists(f'/proc/{f}'): out[int(f)] = (name, hp, tp)
        return out

    def listing(s):
        """[(name, state)] as the tool's CLI reports it."""
        if s.tool == 'tade':
            return [(a['name'], a['state']) for a in (json.loads(s.run('agents', '--json')) or [])]
        ags = json.loads(s.run('agent', 'list'))['result']['agents']
        return [(a.get('name') or a.get('pane_id'), a.get('agent_status')) for a in ags]

    def procs(s):
        """(tool, hosting shells, stand-ins) pid lists: every process carrying this run's BENCH_ID."""
        key = f'BENCH_ID={s.id}'.encode()
        found = {}
        for d in os.listdir('/proc'):
            if not d.isdigit() or int(d) == os.getpid(): continue
            try:
                if key not in open(f'/proc/{d}/environ', 'rb').read().split(b'\0'): continue
                stat = open(f'/proc/{d}/stat').read()
            except OSError: continue
            comm = stat[stat.index('(') + 1:stat.rindex(')')]
            found[int(d)] = (comm, int(stat[stat.rindex(')') + 2:].split()[1]))
        stand = [p for p, (c, _) in found.items() if c == 'claude']
        # pane shells: herdr runs each agent inside a shell that is a child of its server; tade execs the agent itself
        servers = {p for p, (c, _) in found.items() if c == 'herdr' and ' server' in cmdline(p)}
        shells = [p for p, (c, pp) in found.items() if pp in servers and c in ('bash', 'sh')]
        tool = [p for p in found if p not in stand and p not in shells]
        return tool, shells, stand

    def close(s):
        try:
            if s.tool == 'tade': s.run('kill-server', check=False, timeout=10)
            else: s.run('server', 'stop', check=False, timeout=10)
        except Exception: pass
        for sock in s.foreign:
            subprocess.run(['tmux', '-L', sock, 'kill-server'], env=s.env, capture_output=True)
        if s.client: s.client.close()
        time.sleep(0.5)
        # leftovers: only processes carrying this run's id, i.e. started by this benchmark
        for group in s.procs():
            for p in group:
                try: os.kill(p, signal.SIGKILL)
                except OSError: pass
        shutil.rmtree(s.dir, ignore_errors=True)


def mem(pids):
    """(pss_kb, rss_kb) summed over pids."""
    pss = rss = 0
    for p in pids:
        try:
            for l in open(f'/proc/{p}/smaps_rollup'):
                if l.startswith('Pss:'): pss += int(l.split()[1])
                elif l.startswith('Rss:'): rss += int(l.split()[1])
        except OSError: pass
    return pss, rss


def ticks(pids):
    out = {}
    for p in pids:
        try:
            st = open(f'/proc/{p}/stat').read()
            f = st[st.rindex(')') + 2:].split()
            out[p] = sum(map(int, f[11:15]))
        except OSError: pass
    return out


def cmdline(p):
    try: return open(f'/proc/{p}/cmdline', 'rb').read().replace(b'\0', b' ').decode().strip()
    except OSError: return ''
