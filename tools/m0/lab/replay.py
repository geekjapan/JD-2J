import json
import os
import random
import signal
import subprocess
import threading
import time
from base64 import b64decode
from contextlib import contextmanager
from email.utils import formatdate
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

from guard import verify

CLOCK = 946684800
SEED = 54386
FLOW = f'flow=m0{random.Random(SEED).getrandbits(32)}'
HOST = 'https://yousenditdecrypted.com/download/m0'
PIN = 'http://pin.it/m0a'
REDIRECT = 'https://example.invalid/a%2Fb'
HOST_KEYS = ('fileid', 'spaceid', 'versionid', 'directname', 'directsize', 'filename', 'size')
DEFAULT = dict(
    job='host', url=HOST, fileid='file', spaceid='space', versionid='v1', directname='合成.bin', directsize=4096
)
CASES = {
    'metadata': DEFAULT,
    'existing': dict(DEFAULT, filename='original.bin', size=512, url=HOST.replace('https:', 'http:')),
    'missing': dict(DEFAULT, fileid=None),
    'redirect': dict(job='crawl', url=PIN, status=302, location=REDIRECT),
    'missing-location': dict(job='crawl', url=PIN, status=200),
    'not-found': dict(job='crawl', url=PIN, status=404),
    'rate-limit': dict(job='retry', url='/start', status=429),
    'after-redirect': dict(job='retry', url='/start', status=200),
}


def exchanges(case):
    if case['job'] == 'feature':
        return case['steps']
    if case['job'] == 'host':
        return []
    if case['job'] == 'retry':
        return [
            dict(path='/start', code=302, location='/next', set_cookie=FLOW + '; Path=/'),
            dict(path='/next', code=case['status'], cookie=FLOW),
        ]
    return [
        dict(path='/m0a', code=case['status'], location=case.get('location', ''), set_cookie='fixture=ok; Path=/')
    ]


class Replay(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def handle_one_request(self):
        before = len(self.server.events)
        self.raw_requestline = b''
        try:
            super().handle_one_request()
        finally:
            if self.raw_requestline and len(self.server.events) == before:
                self.server.events.append('unexpected request')

    def parse_request(self):
        if not super().parse_request():
            return False
        if (
            self.command != 'GET' or self.request_version not in ('HTTP/1.0', 'HTTP/1.1')
            or self.requestline != f'GET {self.path} {self.request_version}'
            or self.headers.defects or len(self.headers.get_all('Host', [])) != 1
            or len(self.headers.get_all('Cookie', [])) > 1
            or any(k in self.headers for k in ('Authorization', 'Proxy-Authorization', 'Transfer-Encoding'))
            or self.headers.get_all('Content-Length', ['0']) != ['0']
        ):
            self.server.events.append('unexpected request')
            self.send_error(400)
            return False
        return True

    def do_GET(self):
        case = self.server.case
        expected = exchanges(case)
        index = len(self.server.events)
        if (
            index >= len(expected)
            or self.path != expected[index]['path']
            or self.headers.get('Host') != f'127.0.0.1:{self.server.server_port}'
            or self.headers.get('Cookie') != expected[index].get('cookie')
        ):
            self.server.events.append('unexpected request')
            self.send_error(400)
            return
        self.server.events.append(['GET', self.path, bool(index)])
        step = expected[index]
        self.send_response_only(step['code'])
        if step.get('location'):
            self.send_header('Location', step['location'])
        if step.get('set_cookie'):
            self.send_header('Set-Cookie', step['set_cookie'])
        self.send_header('Date', formatdate(CLOCK, usegmt=True))
        body = step.get('body', '').encode()
        if body:
            self.send_header('Content-Type', 'text/html; charset=utf-8')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        if body:
            self.wfile.write(body)
        if case['job'] == 'feature':
            self.server.responses.append(dict(code=step['code'], sha256=sha256(body).hexdigest()))


def read_record(raw):
    def fields(pairs):
        result = dict(pairs)
        if len(result) != len(pairs):
            raise ValueError('duplicate field')
        return result

    def reject_number(_):
        raise ValueError('expected integer')

    return json.loads(raw.decode('utf-8'), object_pairs_hook=fields,
                      parse_constant=reject_number, parse_float=reject_number)


def sidecar(record, port, timeout=30, *, feature=False):
    log = Path('/work/bridge.log')
    with log.open('wb') as out:
        proc = subprocess.Popen(
            ['java', '-Djd2j.observations=true', 'FeatureProbe' if feature else 'Bridge', str(port)],
            start_new_session=True, stdin=subprocess.PIPE, stdout=out, stderr=out
        )
        try:
            proc.communicate((record + '\n').encode(), timeout=timeout)
        finally:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            proc.wait(timeout=5)
            for _ in range(100):
                try:
                    os.killpg(proc.pid, 0)
                except ProcessLookupError:
                    break
                time.sleep(0.01)
            else:
                raise RuntimeError('sidecar process group still running')
            if record in {'hang', 'crash'}:
                child = int(Path('/work', record + '.pid').read_text())
                if Path('/proc', str(child)).exists():
                    raise RuntimeError('orphaned child')
    if proc.returncode:
        raise subprocess.CalledProcessError(proc.returncode, 'Bridge')
    if log.stat().st_size > 16 * 1024**2:
        raise ValueError('oversized bridge log')
    results = [line[10:] for line in log.read_bytes().splitlines() if line.startswith(b'M0_RESULT ')]
    if len(results) != 1 or len(results[0]) > 4096:
        raise ValueError('missing or oversized response')
    return read_record(b64decode(results[0], validate=True))


def run_java(case, server):
    values = [case['job'], case['url']] + [str(case[k]) if case.get(k) is not None else '' for k in HOST_KEYS]
    if any(set(v) & set('\t\n\r') for v in values):
        raise ValueError('invalid record')
    return sidecar('\t'.join(values), server.server_port)


class FixtureServer(HTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        conn.settimeout(5)
        return conn, addr

    def handle_error(self, request, client_address):
        self.events.append('handler failure')


@contextmanager
def fixture(case):
    with FixtureServer(('127.0.0.1', 0), Replay) as server:
        server.case, server.events, server.responses = case, [], []
        thread = threading.Thread(target=server.serve_forever, args=(0.01,), daemon=True)
        thread.start()
        try:
            yield server
        finally:
            server.shutdown()
            thread.join()


def observe(runner):
    output = {}
    for name, case in CASES.items():
        with fixture(case) as server:
            result = runner(case, server)
        expected = {
            'host': [],
            'crawl': [['GET', '/m0a', False]],
            'retry': [['GET', '/start', False], ['GET', '/next', True]],
        }[case['job']]
        if server.events != expected:
            raise RuntimeError(f'{name}: unexpected HTTP sequence')
        output[name] = dict(result, requests=server.events)
    return output


def main():
    verify()
    try:
        sidecar('hang', 0, timeout=1)
        raise RuntimeError('expected timeout')
    except subprocess.TimeoutExpired:
        print('timeout: group gone', flush=True)
    try:
        sidecar('crash', 0)
        raise RuntimeError('expected abnormal exit')
    except subprocess.CalledProcessError as e:
        if e.returncode != 23:
            raise
        print('abnormal exit: group gone', flush=True)
    results = observe(run_java)
    Path('/out/java-observed.json').write_text(json.dumps(results, sort_keys=True, indent=2) + '\n')
    # Preserve the pinned M0 projection separately from the richer compatibility record.
    for name, row in results.items():
        if CASES[name]['job'] == 'host':
            row.pop('metadata')
    Path('/out/java.json').write_text(json.dumps(results, sort_keys=True, indent=2) + '\n')


if __name__ == '__main__':
    main()
