"""Drive the real CLI, an isolated browser and the platform WebView on one REST contract."""

from contextlib import contextmanager, nullcontext
from copy import copy
from http.client import HTTPConnection
from http.server import HTTPServer, ThreadingHTTPServer
import json
import os
from pathlib import Path
import platform
import queue
import re
import shutil
from statistics import median
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from native import DIGEST, Origin, Runner, TOTAL, require, windows_processes
from tools.distribution import ROOT, gui_environment

DESKTOP = ROOT / 'frontend/desktop'
WINDOWS = sys.platform == 'win32'
MAC = sys.platform == 'darwin'
BENCHMARKS = ('wide', 'bench', 'native')


class Fixture(Origin):
    def do_GET(self):
        if self.path in ('/file/alpha', '/v1/alpha'):
            with self.server.lock:
                self.server.events.append((self.path, 0, 4, time.monotonic()))
            self.send_response(200)
            self.send_header('Content-Length', '5')
            self.end_headers()
            self.wfile.write(b'alias')
            return
        if self.path.split('?')[0] == '/small':
            self.send_response(200)
            self.send_header('Content-Length', '5')
            self.end_headers()
            self.wfile.write(b'alias')
            return
        if self.path.split('?')[0] == '/unavailable':
            self.send_error(503)
            return
        if self.path not in ('/busy?signed=PRIVATE', '/pause?signed=PRIVATE'):
            self.send_error(404)
            return
        self.path = self.path.split('?')[0]
        super().do_GET()


def eventually(condition, message, seconds=25):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if condition():
            return
        time.sleep(0.12)
    raise RuntimeError(message)


def wait_for_cleanup(folder):
    # The verified hard link is visible before the queue commit and stage removal.
    eventually(lambda: not any((folder / '.jd2j').glob('*.part*')), 'stale stage after publication')


def terminate(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(6)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(10)


class Pipe:
    def __init__(self, proc):
        self.queue = queue.Queue()
        self.proc = proc
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        for line in self.proc.stdout:
            self.queue.put(line.strip())
        self.queue.put(None)

    def line(self):
        line = self.queue.get(timeout=45)
        require(line is not None, 'early exit')
        require('PRIVATE' not in line and '"token"' not in line, 'sensitive field returned')
        return line

    def send(self, command):
        self.proc.stdin.write(command + '\n')
        self.proc.stdin.flush()

    def command(self, command):
        # Leave room for pairing, the SSE reader and logout within the session's 30 requests/s.
        time.sleep(0.05)
        self.send(command)
        return json.loads(self.line())

    def grant(self, code):
        require(re.fullmatch('[A-Z2-7]{10}', code), 'unexpected challenge')
        self.send('grant ' + code + ' admin')
        require(self.line() == 'ok', 'grant rejected')


@contextmanager
def channel(args, folder, env, *, stderr=None):
    proc = subprocess.Popen(
        args,
        stderr=stderr,
        cwd=folder,
        env=env,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
        encoding='utf-8',
    )
    try:
        yield Pipe(proc)
    finally:
        terminate(proc)
        proc.stdin.close()
        proc.stdout.close()


def click(peer, action, *, enabled=True, **values):
    result = peer.command(json.dumps(dict(action=action, **values)))
    require(result['clicked'] == enabled, 'unexpected native button state for ' + action)
    return result


def snapshot(peer, **values):
    return click(peer, 'snapshot', enabled=False, **values)


def connect_native(peer, daemon, role='admin'):
    request = click(peer, 'connect')
    code = request['code']
    require(re.fullmatch('[A-Z2-7]{10}', code) and code in request['heading'], 'pairing code not visible')
    daemon.send('grant ' + code + ' ' + role)
    require(daemon.line() == 'ok', 'native pairing rejected')
    eventually(lambda: snapshot(peer)['role'] == role, 'native access was not granted')
    return code


def close_native(peer, daemon, code):
    peer.send('{"action":"quit"}')
    require(peer.proc.wait(timeout=10) == 0, 'native exit failed')
    daemon.send('revoke ' + code)
    require(daemon.line() == 'refused', 'native session survived exit')


def job_at(peer, name, state):
    return any(j['name'] == name and j['state'] == state for j in snapshot(peer)['jobs'])


def native_environment(runner):
    env = runner.env.copy()
    for key in ('DISPLAY', 'XAUTHORITY', 'XDG_RUNTIME_DIR', 'WAYLAND_DISPLAY', 'LANG'):
        if key in os.environ:
            env[key] = os.environ[key]
    return env


def native_outage(binary, url, daemon, folder, runner):
    unavailable = threading.Event()

    class Interrupt(Origin):
        def do_GET(self):
            if unavailable.is_set():
                self.send_error(503)
                return
            require(self.path in ('/v1/pair', '/v1/session', '/v1/settings', '/v1/queue', '/v1/leave'), 'route')
            headers = {'Origin': url}
            if self.headers.get('Authorization'):
                headers['Authorization'] = self.headers['Authorization']
            body = None
            if self.command == 'POST':
                require(self.headers['Content-Length'] == '2' and self.rfile.read(2) == b'{}', 'unexpected body')
                headers.update({'X-JD2J': '1', 'Content-Type': 'application/json'})
                body = b'{}'
            conn = HTTPConnection('127.0.0.1', int(url.rsplit(':', 1)[1]), timeout=8)
            try:
                conn.request(self.command, self.path, body=body, headers=headers)
                res = conn.getresponse()
                data = res.read()
                self.send_response(res.status)
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            finally:
                conn.close()

        do_POST = do_GET

    with ThreadingHTTPServer(('127.0.0.1', 0), Interrupt) as observer:
        thread = threading.Thread(target=observer.serve_forever, daemon=True)
        thread.start()
        try:
            address = 'http://127.0.0.1:' + str(observer.server_port)
            with channel([binary, address], folder, native_environment(runner)) as peer:
                require(peer.line() == 'ready', 'outage window start')
                old = connect_native(peer, daemon, 'reader')
                require(snapshot(peer)['jobs'], 'missing jobs before outage')
                unavailable.set()
                eventually(lambda: not snapshot(peer)['role'], 'unavailable session still active')
                lost = snapshot(peer)
                require(not lost['jobs'] and 'revoke ' + old in lost['notice'], 'no logout recovery')
                daemon.send('revoke ' + old)
                require(daemon.line() == 'ok', 'session could not be revoked from daemon')
                unavailable.clear()
                code = connect_native(peer, daemon, 'reader')
                require(code != old and job_at(peer, 'check.bin', 'complete'), 'queue lost after outage')
                close_native(peer, daemon, code)
        finally:
            observer.shutdown()
            thread.join()


def check_native(binaries, url, daemon, folder, runner):
    binary = binaries['native']
    server = runner.server
    with channel([binary, url], folder, native_environment(runner)) as peer:
        require(peer.line() == 'ready', 'native start')
        code = click(peer, 'connect')['code']
        require(code and not click(peer, 'connect')['code'], 'could not cancel native pairing')
        daemon.send('grant ' + code + ' admin')
        require(daemon.line() == 'refused', 'cancelled pairing was accepted')
        print('native-window: requested and withdrew pairing', flush=True)
        code = connect_native(peer, daemon, 'reader')
        require('閲覧' in snapshot(peer)['heading'], 'missing reader state')
        click(peer, 'save', enabled=False)
        click(peer, 'propose', enabled=False)
        daemon.send('revoke ' + code)
        require(daemon.line() == 'ok', 'failed to revoke reader')
        eventually(lambda: not snapshot(peer)['role'], 'reader session did not end')
        connect_native(peer, daemon)
        bad = click(peer, 'save', parts='17', priority='0')
        require('入力' in bad['notice'], 'invalid settings not explained')
        saved = click(peer, 'save', parts='1', priority='4', notify=True)
        require(saved['parts'] == '1' and saved['priority'] == '4' and saved['notify'], 'settings not saved')
        click(peer, 'propose', file='hold.bin', url=runner.origin + '/item/alpha', plugin='test-link.dsl')
        click(peer, 'save', enabled=False)
        click(peer, 'discard')
        require(not click(peer, 'connect')['role'], 'disconnect')
        code = connect_native(peer, daemon, 'operator')
        click(peer, 'save', enabled=False)
        state = click(peer, 'refresh')
        require(state['priority'] == '4' and state['notify'], 'settings lost across reconnect')
        bad = click(peer, 'propose', url='invalid-PRIVATE')
        require('入力' in bad['notice'] and bad['cleared'], 'invalid input not explained or retained')
        details = dict(file='check.bin', url=runner.origin + '/pause?signed=PRIVATE', size=str(TOTAL), hash=DIGEST)
        for decision in ('discard', 'confirm'):
            plan = click(peer, 'propose', **details)
            require(
                plan['cleared'] and not plan['jobs'] and not server.events
                and all(s in plan['review'] for s in (runner.origin, 'check.bin', DIGEST, str(TOTAL), '優先度 4')),
                'direct native plan',
            )
            click(peer, decision)
        require(server.blocked.wait(20), 'native pause checkpoint')
        current = click(peer, 'refresh')
        job = current['jobs'][0]
        require('1 件' in current['title'] and 0 < job['received'] < TOTAL and job['priority'] == 4, 'progress')
        click(peer, 'pause', job='check.bin')
        eventually(lambda: job_at(peer, 'check.bin', 'paused'), 'native pause')
        server.release.set()
        click(peer, 'resume', job='check.bin')
        eventually(lambda: job_at(peer, 'check.bin', 'complete'), 'native resume')
        runner.check(folder, 'check.bin')
        require(sum(p == '/pause' and offset == 0 for p, offset, *_ in server.events) == 1, 'native restarted')
        plan = click(peer, 'propose', file='crawler.bin', url=runner.origin + '/item/alpha', plugin='test-link.dsl')
        require(
            'test-link.dsl' in plan['review'] and '配布 1' in plan['review']
            and 'GET・途中再開なし' in plan['review'] and all(p != '/v1/alpha' for p, *_ in server.events),
            'native installed plugin plan',
        )
        click(peer, 'confirm')
        eventually(lambda: job_at(peer, 'crawler.bin', 'complete'), 'native plugin transfer')
        require(
            (folder / 'crawler.bin').read_bytes() == b'alias'
            and sum(p == '/v1/alpha' for p, *_ in server.events) == 1,
            'native plugin output',
        )
        click(peer, 'propose', file='cancel.bin', url=runner.origin + '/busy?signed=PRIVATE')
        click(peer, 'confirm')
        eventually(lambda: any(j['name'] == 'cancel.bin' and j['received'] > 0 for j in snapshot(peer)['jobs']),
                   'native cancellation checkpoint')
        with channel([binaries['cli'], 'remote', url], folder, runner.env) as seed:
            daemon.grant(json.loads(seed.line())['code'])
            require(json.loads(seed.line())['role'] == 'admin', 'seed session')
            for i in range(18):
                seed.command('add ' + json.dumps(dict(url=runner.origin + '/file/alpha', name=f'a&b-{i}.bin')))
            seed.send('quit')
            require(seed.proc.wait(timeout=8) == 0, 'seed exit')
        eventually(lambda: job_at(peer, 'a&b-17.bin', 'complete'), 'long queue')
        require('a&b-0.bin' in snapshot(peer, job='a&b-0.bin')['selected'], 'ampersand in job name')
        snapshot(peer, job='cancel.bin')
        position = click(peer, 'scroll', enabled=False)['scroll']
        require(position > 0, 'queue shorter than viewport')
        click(peer, 'cancel')
        server.cancelled.set()
        eventually(lambda: job_at(peer, 'cancel.bin', 'cancelled'), 'native cancel')
        current = snapshot(peer)
        require(current['scroll'] == position and 'cancel.bin' in current['selected'], 'lost queue position')
        wait_for_cleanup(folder)
        require(not (folder / 'cancel.bin').exists(), 'cancelled file published')
        click(peer, 'propose', file='bad.bin', url=runner.origin + '/file/alpha', hash='0' * 64)
        click(peer, 'confirm')
        eventually(lambda: job_at(peer, 'bad.bin', 'failed'), 'native digest mismatch')
        require('不一致' in snapshot(peer, job='bad.bin')['selected'] and not (folder / 'bad.bin').exists(),
                'native failure guidance')
        close_native(peer, daemon, code)
    native_outage(binary, url, daemon, folder, runner)
    print('native-boundary approval-lock scroll outage revoke reconnect window-close PASS', flush=True)
    print('native-controls reader revoke reconnect operator settings plan discard pause resume digest plugin cancel failure logout PASS', flush=True)


def populate_native(peer, daemon, runner):
    code = connect_native(peer, daemon)
    if not snapshot(peer)['jobs']:
        click(peer, 'propose', file='sample.bin', url=runner.origin + '/file/alpha')
        click(peer, 'confirm')
    eventually(lambda: job_at(peer, 'sample.bin', 'complete'), 'sample task failed')
    require('1 件' in snapshot(peer)['title'], 'native queue not populated')
    return code


def check_cli(cli, url, daemon, folder, runner):
    with channel([cli, 'remote', url], folder, runner.env) as peer:
        daemon.grant(json.loads(peer.line())['code'])
        require(json.loads(peer.line()) == {'role': 'admin'}, 'no role')
        require(peer.command('list') == [], 'expected empty queue')
        peer.command('settings {"parts":1,"priority":4,"notify":true}')
        require(
            peer.command('settings')['settings']['priority'] == 4,
            'settings not applied',
        )
        peer.command('plugin {"id":"example-crawler","enabled":true}')
        require(peer.command('preview example-crawler')['links'] == 1, 'preview')
        peer.command('account {"name":"testreader","role":"reader"}')
        require(peer.command('admin')['accounts'] == {'testreader': 'reader'}, 'account')

        def add(name, endpoint):
            return peer.command(
                'add '
                + json.dumps(
                    dict(
                        name=name,
                        url=runner.origin + endpoint + '?signed=PRIVATE',
                        sha256=DIGEST,
                    )
                )
            )

        details = dict(name='check.bin', url=runner.origin + '/pause?signed=PRIVATE', size=TOTAL, sha256=DIGEST)
        for answer in ('discard', 'confirm'):
            plan = peer.command('plan ' + json.dumps(details))
            require(
                plan['origin'] == runner.origin and plan['name'] == 'check.bin' and plan['size'] == TOTAL
                and plan['sha256'] == DIGEST and 'id' not in plan and 'url' not in plan
                and peer.command('list') == [] and not runner.server.events, 'plan before approval',
            )
            job = peer.command(answer)
            if answer == 'discard':
                require(job == {} and not runner.server.events and peer.command('list') == [],'discarded plan')
        require(
            job['priority'] == 4 and runner.server.blocked.wait(20),
            'did not reach pause checkpoint',
        )
        current = peer.command('next')['jobs'][0]
        require(current['id'] == job['id'] and 0 < current['received'] < TOTAL, 'progress')
        peer.command('pause ' + job['id'])
        eventually(lambda: peer.command('list')[0]['state'] == 'paused', 'pause')
        runner.server.release.set()
        peer.command('resume ' + job['id'])
        eventually(lambda: peer.command('list')[0]['state'] == 'complete', 'resume')
        wait_for_cleanup(folder)
        runner.check(folder, 'check.bin')
        peer.command('plugin ' + json.dumps(dict(id='example-hoster', origin=runner.origin, enabled=True)))
        peer.command('site {"name":"library","plugin":"example-hoster"}')
        mapped = peer.command(
            'plan '
            + json.dumps(
                dict(
                    url=runner.origin + '/item/alpha',
                    name='alias.bin',
                    plugin='example-hoster',
                    site='library',
                )
            )
        )

        require(mapped['plugin'] == 'example-hoster' and mapped['origin'] == runner.origin
                and mapped['site'] == 'library' and len(peer.command('list')) == 1, 'plugin confirmation')
        peer.command('confirm')

        def plan_done():
            current = peer.command('list')[1]
            require(current['state'] != 'failed', 'plugin transfer failed')
            return current['state'] == 'complete'

        eventually(plan_done, 'plugin transfer')
        if runner.origin.startswith('https://'):
            slot = 'test-link.dsl'
            require(peer.command('settings')['crawlers'] == {slot: runner.origin}, 'missing pinned crawler')
            details = dict(name='crawler.bin', url=runner.origin + '/item/alpha', plugin=slot)
            for answer in ('discard', 'confirm'):
                plan = peer.command('plan ' + json.dumps(details))
                require(
                    plan['plugin'] == slot and plan['sequence'] == '1' and plan['origin'] == runner.origin
                    and plan['parts'] == 1 and 'url' not in plan and len(peer.command('list')) == 2
                    and not any(path == '/v1/alpha' for path, *_ in runner.server.events),
                    'installed plan before approval',
                )
                peer.command(answer)
            eventually(lambda: peer.command('list')[-1]['state'] == 'complete', 'installed transfer')
        peer.command('site {"name":"library","plugin":"remove"}')
        require(peer.command('settings')['sites'] == {}, 'site removal')
        add('background.bin', '/busy')
        eventually(lambda: any(j['name'] == 'background.bin' and j['received'] > 0 for j in peer.command('next')['jobs']), 'background task')
        peer.send('quit')
        require(peer.proc.wait(timeout=10) == 0, 'CLI exit')


def chrome():
    names = ['google-chrome', 'chromium', 'chrome', 'chromium-browser']
    if MAC:
        names.append('/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')
    if WINDOWS:
        for key in ('PROGRAMFILES', 'PROGRAMFILES(X86)'):
            if key in os.environ:
                names.append(str(Path(os.environ[key]) / 'Google/Chrome/Application/chrome.exe'))
    for name in names:
        path = shutil.which(name)
        if path:
            return path
    raise RuntimeError('install Google Chrome or Chromium for the browser test')


def processes():
    if WINDOWS:
        return windows_processes()
    args = ['/bin/ps', '-axo', 'pid=,ppid=,rss=,comm=']
    table = {}
    for line in subprocess.check_output(args, timeout=30).decode(errors='replace').splitlines():
        fields = line.split(None, 3)
        if len(fields) == 4 and all(f.isdigit() for f in fields[:3]):
            pid, parent, rss = map(int, fields[:3])
            table[pid] = (parent, rss * 1024, Path(fields[3]).name.lower())
    return table


def measure(before, server, window, native=False):
    table = processes()
    members = {window, server}
    if MAC and not native:
        members.update(
            pid
            for pid, (_, _, name) in table.items()
            if pid not in before and name.startswith('com.apple.webkit.')
        )
    while True:
        added = {pid for pid, (parent, _, _) in table.items() if parent in members} - members
        if not added:
            break
        members.update(added)
    helpers = members - {window, server}
    names = [table[pid][2] for pid in helpers]
    require(
        any('webkit' in name or 'webview' in name for name in names) != native,
        'unexpected WebView process count',
    )
    core = table[server][1]
    app = table[window][1]
    children = sum(table[pid][1] for pid in helpers)
    require(min(core, app) > 0 and all(table[pid][1] > 0 for pid in helpers), 'missing process memory')
    return dict(
        core=core,
        window=app,
        helpers=children,
        helper_count=len(helpers),
        rss=core + app + children,
    )


def window(mode, binary, url, daemon, folder, runner, profile, start, before):
    env = os.environ.copy()
    if mode in ('browser', 'archive'):
        args = [
            chrome(),
            '--headless=new',
            '--no-first-run',
            '--no-default-browser-check',
            '--disable-background-networking',
            '--disable-sync',
            '--disable-component-update',
            '--disable-extensions',
            '--disable-default-apps',
            '--window-size=390,844',
            '--user-data-dir=' + str(profile),
            url,
        ]
        if mode == 'archive':
            verify_assets(url)
            args = ['node', ROOT / 'tests/ui/driver/archive.js', url, runner.origin, DIGEST, *args[:-1]]
    else:
        env.update(
            JD2J_TEST_MODE=mode,
            JD2J_TEST_ORIGIN=runner.origin,
            JD2J_TEST_DIGEST=DIGEST,
            WEBVIEW2_USER_DATA_FOLDER=str(profile),
            XDG_DATA_HOME=str(profile / 'data'),
            XDG_CACHE_HOME=str(profile / 'cache'),
        )
        args = [binary, url]
    launch = time.perf_counter()
    proc = subprocess.Popen(
        args,
        env=env,
        cwd=folder,
        stdin=subprocess.PIPE if mode == 'native' else None,
        stdout=subprocess.DEVNULL if mode == 'browser' else subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        text=True,
        encoding='utf-8',
        errors='replace',
    )
    try:
        feedback = daemon if mode == 'browser' else Pipe(proc)
        first = feedback.line()
        ready = time.perf_counter()
        require(
            first == 'ready' and proc.poll() is None,
            'no visible login page, stage ' + (first if first.startswith('failed-') else 'startup'),
        )
        if mode in BENCHMARKS:
            size = []
            if mode == 'native':
                code = populate_native(feedback, daemon, runner)
            else:
                viewport = re.fullmatch(r'size-(\d+)-(\d+)', feedback.line())
                require(viewport is not None, 'unknown WebView dimensions')
                size = list(map(int, viewport.groups()))
                challenge = feedback.line()
                require(challenge.startswith('pair-'), 'benchmark pairing')
                code = challenge[5:]
                daemon.grant(code)
                event = feedback.line()
                require(event == 'populated', event if event.startswith('failed-') else 'benchmark queue')
            require((folder / 'sample.bin').read_bytes() == b'alias', 'benchmark transfer')
            time.sleep(2)
            require(proc.poll() is None and daemon.proc.poll() is None, 'window closed before sample')
            record = measure(before, daemon.proc.pid, proc.pid, native=mode == 'native')
            record['complete'] = 1
            if mode == 'native':
                close_native(feedback, daemon, code)
            else:
                daemon.send('revoke ' + code)
                require(daemon.line() == 'ok', 'benchmark cleanup')
            record['viewport'] = size
            record.update(
                start_ms=round(1000 * (ready - start), 3),
                window_ms=round(1000 * (ready - launch), 3),
            )
            return record
        challenge = feedback.line()
        if challenge.startswith('failed-'):
            # A daemon that is stopping reports its reason only after it has closed the queue.
            try:
                raise RuntimeError(f'{challenge}, daemon exit {daemon.proc.wait(timeout=10)}')
            except subprocess.TimeoutExpired:
                raise RuntimeError(challenge + ', daemon running') from None
        require(challenge.startswith('pair-'), 'no pairing request')
        daemon.grant(challenge[5:])
        final = 'close' if mode == 'desktop' else 'detached'
        for expected in ('configured', 'paused', 'aliased', 'mapped', 'transferring', final):
            try:
                actual = feedback.line()
            except queue.Empty:
                with runner.server.lock:
                    count = sum(path == '/busy' for path, *_ in runner.server.events)
                raise RuntimeError(
                    f'{mode} timeout waiting for {expected} (background requests {count})'
                ) from None
            detail = actual if actual.startswith('failed-') else 'unexpected signal'
            require(actual == expected, mode + ' expected ' + expected + ', ' + detail)
            print('interface-step', mode, expected, flush=True)
            if expected == 'paused':
                require(runner.server.blocked.is_set(), 'origin not at checkpoint')
                runner.server.release.set()
        if mode == 'desktop':
            require(proc.wait(timeout=15) == 0, 'window close handler failed')
            daemon.send('revoke ' + challenge[5:])
            require(daemon.line() in ('ok', 'refused'), 'session cleanup')
            print('interface-close connected desktop', flush=True)
        else:
            if mode == 'archive':
                require(proc.wait(timeout=15) == 0, 'packaged browser driver exit')
            else:
                require(proc.poll() is None, 'early browser exit')
            daemon.send('revoke ' + challenge[5:])
            require(daemon.line() == 'refused', 'session survived explicit logout')
    finally:
        terminate(proc)
        if proc.stdin:
            proc.stdin.close()
        if proc.stdout:
            proc.stdout.close()


def verify_assets(address):
    conn = HTTPConnection(address.split('://')[1], timeout=5)
    try:
        for resource, name in [('/', 'index.html'), ('/app.js', 'app.js'), ('/style.css', 'style.css')]:
            conn.request('GET', resource)
            response = conn.getresponse()
            require(
                response.status == 200
                and response.read(2**20) == (ROOT / 'frontend/web' / name).read_bytes(),
                'packaged UI changed',
            )
    finally:
        conn.close()


def window_endpoint(pid):
    # Only the listener of this test's desktop child is eligible.
    if WINDOWS:
        query = f'Get-NetTCPConnection -OwningProcess {pid} -State Listen -LocalAddress 127.0.0.1 -ErrorAction SilentlyContinue | Select-Object -ExpandProperty LocalPort'
        cmd = ['powershell.exe', '-NoProfile', '-NonInteractive', '-Command', query]
        pattern = r'([0-9]+)'
    else:
        cmd = ['lsof', '-nP', '-a', '-p', str(pid), '-iTCP', '-sTCP:LISTEN', '-Fn']
        pattern = r'n127\.0\.0\.1:([0-9]+)'
    result = subprocess.run(cmd, capture_output=True, text=True, errors='replace', timeout=15)
    ports = re.findall('^' + pattern + '$', result.stdout, re.MULTILINE)
    require(result.returncode == 0 and len(ports) == 1, 'desktop listener not uniquely identified')
    return 'http://127.0.0.1:' + ports[0]


def check_webview(binary, url, daemon, folder, env):
    # Only the isolated reader session crosses this loopback observer. No browser driver is running.
    steps = ['pair', 'session', 'queue/events']
    auth = challenge = None

    class Reader(Origin):
        timeout = 10

        def do_POST(self):
            nonlocal auth, challenge
            step = steps[0]
            if self.path != '/v1/' + step or self.headers.get('Authorization') != auth:
                self.send_error(403)
                return
            headers = {'Origin': url}
            body = None
            if step == 'pair':
                if (self.command != 'POST' or self.headers.get('Content-Length') != '2'
                        or self.headers.get('X-JD2J') != '1' or self.rfile.read(2) != b'{}'):
                    self.send_error(403)
                    return
                headers.update({'X-JD2J': '1', 'Content-Type': 'application/json'})
                body = b'{}'
            elif self.command == 'GET':
                headers['Authorization'] = auth
            else:
                self.send_error(403)
                return
            upstream = HTTPConnection('127.0.0.1', int(url.rsplit(':', 1)[1]), timeout=8)
            try:
                upstream.request(self.command, self.path, body=body, headers=headers)
                response = upstream.getresponse()
                require(response.status == (201 if step == 'pair' else 200), 'unexpected reader response')
                if step == 'queue/events':
                    data = response.readline(65536)
                    require(data.startswith(b'data: ') and data.endswith(b'\n'), 'no queue event')
                    jobs = json.loads(data[6:])['jobs']
                    require(
                        len(jobs) == 3 and sorted(job['state'] for job in jobs) == ['complete','complete','running'],
                        'unexpected first reader snapshot',
                    )
                    require(output.queue.empty(), 'WebView ready before first snapshot')
                    data += b'\n'
                else:
                    data = response.read(4096)
                    result = json.loads(data)
                    if step == 'pair':
                        challenge = result['code']
                        require(re.fullmatch('[A-Z2-7]{10}', challenge), 'invalid reader challenge')
                        auth = 'Bearer ' + result['token']
                        daemon.send('grant ' + challenge + ' reader')
                        require(daemon.line() == 'ok', 'reader grant failed')
                    else:
                        require(result['role'] == 'reader', 'different role')
                self.send_response(response.status)
                self.send_header('Content-Type', response.getheader('Content-Type'))
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)
                steps.pop(0)
            finally:
                upstream.close()

        do_GET = do_POST

    with HTTPServer(('127.0.0.1', 0), Reader) as observer:
        observer.timeout = 35
        address = 'http://127.0.0.1:' + str(observer.server_port)
        proc = subprocess.Popen([binary, '-connect', address], cwd=folder, env=env,
                                stdout=subprocess.PIPE, text=True, encoding='utf-8', errors='replace')
        output = Pipe(proc)
        try:
            for step in ('pair', 'session', 'queue/events'):
                observer.handle_request()
                require(step not in steps and proc.poll() is None, 'packaged WebView did not reach ' + step)
            require(output.line() == 'connected' and proc.poll() is None, 'first queue not rendered')
        finally:
            terminate(proc)
            proc.stdout.close()
        daemon.send('revoke ' + challenge)
        require(daemon.line() == 'ok', 'reader cleanup')
        print('packaged-webview visible-connect reader-session queue-rendered revoked', flush=True)


@contextmanager
def packaged_window(binary, url, daemon, folder, runner, profile):
    env = dict(
        os.environ,
        PATH=runner.env['PATH'],
        JAVA_HOME='',
        JDK_HOME='',
        CLASSPATH='',
        WEBVIEW2_USER_DATA_FOLDER=str(profile) + '-wv',
        XDG_DATA_HOME=str(profile) + '-data',
        XDG_CACHE_HOME=str(profile) + '-cache',
    )
    before = processes()
    proc = subprocess.Popen([binary, url], cwd=folder, env=env)
    try:

        def running():
            require(proc.poll() is None and daemon.proc.poll() is None, 'packaged process stopped')
            try:
                return measure(before, daemon.proc.pid, proc.pid)['helper_count'] > 0
            except RuntimeError:
                return False

        eventually(running, 'packaged WebView did not launch', 45)
        yield window_endpoint(proc.pid)
        require(proc.poll() is None, 'desktop exited during transfer')
        print('portable-gui: daemon and WebView started with empty PATH directory', flush=True)
    finally:
        terminate(proc)
    check_webview(binary, url, daemon, folder, env)


def trial(mode, folder, runner, binaries, profile):
    server = runner.server
    server.events.clear()
    server.blocked.clear()
    server.release.clear()
    server.cancelled.clear()
    packaged = 'probe' not in binaries
    args = [binaries['daemon'], '-dir', folder]
    # The fixture flag requires an unused queue. Reopen the completed task with the normal daemon.
    if packaged or mode in BENCHMARKS and not (folder / '.jd2j').exists():
        args.extend(['-fixture-origin', runner.origin])
    elif mode not in BENCHMARKS:
        args = [binaries['probe'], folder, runner.origin, DIGEST, mode]
    before = processes() if mode in BENCHMARKS else {}
    launch = time.perf_counter()
    try:
        with channel(args, folder, runner.env) as daemon:
            if not packaged and mode not in BENCHMARKS:
                runner = copy(runner)
                runner.origin = daemon.line()
                require(re.fullmatch(r'https://127\.0\.0\.1:[0-9]+', runner.origin), 'missing TLS fixture')
            url = daemon.line()
            require(re.fullmatch(r'http://127\.0\.0\.1:[0-9]+', url), 'listener not ready')
            result = None
            if mode == 'device':
                check_native(binaries, url, daemon, folder, runner)
            elif mode == 'cli':
                check_cli(binaries['cli'], url, daemon, folder, runner)
            else:
                desktop = packaged and mode == 'desktop'
                view = (
                    packaged_window(binaries['desktop'], url, daemon, folder, runner, profile)
                    if desktop
                    else nullcontext(url)
                )
                with view as address:
                    result = window(
                        'archive' if packaged else mode,
                        binaries.get('native' if mode == 'native' else 'window'),
                        address,
                        daemon,
                        folder,
                        runner,
                        profile,
                        launch,
                        before,
                    )
            if mode not in BENCHMARKS and mode != 'device':
                require(
                    not (folder / 'background.bin').exists() and daemon.proc.poll() is None,
                    'background transfer gate',
                )
                server.cancelled.set()
                eventually(
                    lambda: (folder / 'background.bin').exists(),
                    'transfer stopped when client exited',
                    40,
                )
                wait_for_cleanup(folder)
                jobs = runner.call(folder, 'list')
                if not packaged and mode != 'cli':
                    failed = {j['name']: j['error'] for j in jobs if j['state'] == 'cancelled'}
                    require(failed == {'mismatch.bin': 'content verification failed', 'retry.bin': 'HTTP 503'},
                            'explained failures')
                    jobs = [j for j in jobs if j['name'] not in failed]
                expected = ['alias.bin', 'background.bin', 'check.bin']
                if not packaged:
                    expected.append('crawler.bin')
                    require(
                        (folder / 'crawler.bin').read_bytes() == b'alias'
                        and sum(path == '/v1/alpha' for path, *_ in server.events) == 1,
                        'installed transfer did not resolve exactly once',
                    )
                require(
                    sorted(job['name'] for job in jobs) == expected
                    and all(job['state'] == 'complete' for job in jobs)
                    and daemon.proc.poll() is None,
                    'client exit left unfinished work',
                )
                print(
                    'packaged-finalized' if packaged else 'interface-finalized',
                    mode,
                    f'complete={len(expected)} pending=0',
                    flush=True,
                )
                runner.check(folder, 'check.bin')
                runner.check(folder, 'background.bin')
                require(
                    (folder / 'alias.bin').read_bytes() == b'alias'
                    and sum(path == '/file/alpha' for path, *_ in server.events) == 1,
                    'plugin plan did not resolve exactly once',
                )
                require(
                    sum(path == '/pause' and offset == 0 for path, offset, _, _ in server.events) == 1,
                    'restarted at zero',
                )
            daemon.send('stop')
            require(daemon.proc.wait(timeout=15) == 0, 'daemon exit')
            return result
    finally:
        server.release.set()
        server.cancelled.set()


def build(folder):
    files = {
        name: folder / (name + ('.exe' if WINDOWS else ''))
        for name in ('cli', 'desktop', 'probe', 'daemon', 'window', 'native')
    }
    os.environ.update(GOWORK='off', CGO_ENABLED='0')
    base = ['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false']
    for name, path in [
        ('cli', './cmd/jd2j'),
        ('daemon', './cmd/daemon'),
        ('probe', './tests/ui'),
    ]:
        tags = ['-tags', 'interface_probe'] if name == 'probe' else []
        subprocess.run([*base, *tags, '-o', files[name], path], check=True, cwd=ROOT)
    tags = 'production,release' + (',gtk3' if sys.platform == 'linux' else '')
    ld = '-s -w' + (' -H windowsgui' if WINDOWS else '')
    env = gui_environment()
    for args in [
        ['go', 'mod', 'download'],
        ['go', 'mod', 'verify'],
        ['go', 'vet', '-mod=readonly', '-tags', tags, './...'],
        ['go', 'test', '-v', '-count=1', '-mod=readonly', '-tags', tags, './...'],
        [*base, '-tags', tags, '-ldflags', ld, '-o', files['desktop'], '.'],
        [*base, '-tags', tags + ',interface_probe', '-ldflags', ld, '-o', files['window'], '.'],
        ['git', 'diff', '--exit-code', '--', 'go.mod', 'go.sum'],
    ]:
        subprocess.run(args, check=True, cwd=DESKTOP, env=env)
    native_env = dict(env, CGO_ENABLED='1')
    for args in [
        ['go', 'vet', '-tags', 'interface_probe', './frontend/native'],
        ['go', 'test', '-v', '-count=1', './frontend/native'],
        [*base, '-tags', 'interface_probe', '-ldflags', '-s -w', '-o', files['native'], './frontend/native'],
    ]:
        subprocess.run(args, check=True, cwd=ROOT, env=native_env)
    return files


def compare_windows(root, runner, binaries):
    samples = {side: dict(cold=[], warm=[]) for side in BENCHMARKS}
    context = dict(
        os=platform.system(),
        version=platform.release(),
        arch=platform.machine(),
        plugins=2,
        cpus=os.cpu_count(),
        load=os.getloadavg() if hasattr(os, 'getloadavg') else None,
    )
    folder = root / 'transfers-native'
    folder.mkdir(mode=0o700)
    trial('device', folder, runner, binaries, None)
    for i in range(5):
        k = i % len(BENCHMARKS)
        for side in BENCHMARKS[k:] + BENCHMARKS[:k]:
            folder = root / f'{side}-session-{i}'
            folder.mkdir(mode=0o700)
            profile = root / f'{side}-profile-{i}'
            for mode in ('cold', 'warm'):
                record = trial(side, folder, runner, binaries, profile)
                print('interface-sample', side, mode, i + 1, record, flush=True)
                samples[side][mode].append(record)
    for mode in ('cold', 'warm'):
        for current, old in zip(samples['bench'][mode], samples['wide'][mode], strict=True):
            require(
                all(0 < x < y for x, y in zip(current['viewport'], old['viewport'], strict=True)),
                'window sizes unchanged',
            )
    for phase in ('cold', 'warm'):
        totals = {side: [r['rss'] for r in samples[side][phase]] for side in BENCHMARKS}
        for side, values in totals.items():
            print('ui-budget', phase, side, 'within=' + str(sum(n <= 150_000_000 for n in values)),
                  'median_bytes=' + str(median(values)), 'delta_vs_bench=' + str(median(values) - median(totals['bench'])))
    print(
        'ui-comparison '
        + json.dumps(dict(context, **samples), separators=(',', ':')),
        flush=True,
    )
    return dict(context, **samples['bench'])


@contextmanager
def fixture(root, binaries):
    with ThreadingHTTPServer(('127.0.0.1', 0), Fixture) as server:
        server.events = []
        server.lock = threading.Lock()
        server.blocked = threading.Event()
        server.release = threading.Event()
        server.cancelled = threading.Event()
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield Runner(binaries['cli'], root, server)
        finally:
            server.shutdown()
            thread.join()


def test_clients(root, runner, binaries):
    for mode in ['cli', 'browser', 'desktop']:
        print('testing', mode, flush=True)
        folder = root / ('transfers-' + mode)
        folder.mkdir(mode=0o700)
        trial(mode, folder, runner, binaries, root / (mode + '-profile'))
        print(
            'interface-pass' if 'probe' in binaries else 'packaged-pass',
            mode,
            'pause resume digest background preferences plugin account audit plan confirm discard',
            flush=True,
        )


def main():
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        binaries = build(root)
        with fixture(root, binaries) as runner:
            prod = root / 'production'
            prod.mkdir(mode=0o700)
            with channel([binaries['daemon'], '-dir', prod], prod, runner.env) as daemon:
                require(
                    daemon.line().startswith('http://127.0.0.1:'),
                    'production daemon failed',
                )
                daemon.send('stop')
                require(daemon.proc.wait(timeout=15) == 0, 'production daemon shutdown')
            test_clients(root, runner, binaries)
            result = compare_windows(root, runner, binaries)
            print('ui-metrics ' + json.dumps(result, separators=(',', ':')), flush=True)


if __name__ == '__main__':
    main()
