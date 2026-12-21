"""Carry the tested SVN payloads through real installation and approval on a private queue."""

from base64 import b64decode, b64encode
from contextlib import contextmanager
from hashlib import sha256
from http.server import ThreadingHTTPServer
import json
import os
import re
import subprocess
import threading
import time

from compiler.distribution import package, release_id, request
from interface import channel, eventually
from native import Origin, require
from test_distribution import authorization


class Files(Origin):
    def do_GET(self):
        self.server.events.append(self.path)
        if self.path not in ('/v2/a', '/v2/ax') or 'Range' in self.headers:
            self.send_error(400)
            return
        data = self.path.encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)


@contextmanager
def rehearsal(root):
    flags = ['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false']
    for name, package_dir, tag in (
        ('sign', './tests/signing', 'signing_fixture'),
        ('daemon', './tests/ui', 'interface_probe'),
        ('cli', './cmd/jd2j', ''),
        ('pluginctl', './cmd/pluginctl', ''),
    ):
        subprocess.run([*flags, '-tags', tag, '-o', root / name, package_dir],
                       env=dict(os.environ, CGO_ENABLED='0', GOWORK='off'), timeout=180, check=True)
    folder = root / 'queue'
    folder.mkdir(mode=0o700)
    env = dict(PATH='', HOME=str(root), JAVA_HOME='')
    with ThreadingHTTPServer(('127.0.0.1', 0), Files) as source, channel([root / 'sign'], root, env) as signer:
        public = signer.line()
        require(re.fullmatch('[a-f0-9]{64}', public), 'no test signer')
        source.events = []
        thread = threading.Thread(target=source.serve_forever, daemon=True)
        thread.start()
        address = 'http://127.0.0.1:' + str(source.server_port)
        try:
            with channel([root / 'daemon', folder, address, public, 'tracking'], folder, env) as daemon:
                origin, endpoint = daemon.line(), daemon.line()
                require(re.fullmatch('https://127[.]0[.]0[.]1:[0-9]+', origin), 'test TLS origin')
                yield Delivery(root, folder, env, signer, public, daemon, endpoint, origin, source.events)
                daemon.send('stop')
                require(daemon.proc.wait(timeout=15) == 0, 'daemon shutdown')
        finally:
            source.shutdown()
            thread.join()
        signer.proc.stdin.close()
        require(signer.proc.wait(timeout=10) == 0, 'signer shutdown')


class Delivery:
    def __init__(self, root, folder, env, signer, public, daemon, endpoint, origin, events):
        self.root, self.folder, self.env = root, folder, env
        self.signer, self.public, self.daemon = signer, public, daemon
        self.endpoint, self.origin, self.events = endpoint, origin, events
        self.head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
        self.signed = 0

    def sign(self, public, data):
        require(public == self.public, 'unexpected signer')
        self.signer.send(b64encode(data).decode())
        self.signed += 1
        return b64decode(self.signer.line(), validate=True)

    @contextmanager
    def connection(self):
        cmd = [self.root / 'cli', 'remote', self.endpoint]
        with channel(cmd, self.folder, self.env, stderr=subprocess.STDOUT) as peer:
            self.daemon.grant(json.loads(peer.line())['code'])
            require(json.loads(peer.line()) == {'role': 'admin'}, 'grant')
            yield peer
            if peer.proc.poll() is None:
                peer.send('quit')
                require(peer.proc.wait(timeout=10) == 0, 'client shutdown')

    def exercise(self, runtime, builder, first, second):
        started = time.monotonic_ns()
        slot = 'fixture-mapper.' + runtime
        base = [self.root / 'pluginctl', '-dir', self.folder, '-key', self.public, '-id', 'fixture-mapper',
                '-runtime', runtime, '-origin', self.origin]
        before = len(self.events)
        now = int(time.time())

        def issue(result, sequence, rollback=0):
            args = (result, runtime, self.head, authorization(result, runtime, self.head), builder)
            terms = dict(sequence=sequence, issued=now - 1, expires=now + 600, rollout=100, rollback_of=rollback)
            permit = release_id(self.public, request(*args, **terms))
            return package(*args, self.sign, public=self.public, permit=permit, **terms)

        def invoke(action, *args, data=b'', rejected=False):
            p = subprocess.run([base[0], action, *base[1:], *args], cwd=self.folder, env=self.env, input=data,
                               capture_output=True, timeout=30)
            require(p.returncode == int(rejected) and not p.stdout, 'unexpected ' + action + ' result')

        def check_stage(label, signed):
            dest = self.root / (runtime + '-stage-' + str(label))
            invoke('stage', dest)
            require((dest / (slot + '.jd2j')).read_bytes() == signed, 'active package changed')

        def plan(peer, sequence, name, expected):
            data = dict(plugin=slot, url=self.origin + '/old/a', name=name, sha256=sha256(expected).hexdigest())
            reply = peer.command('plan ' + json.dumps(data))
            require(reply['origin'] == self.origin and reply['plugin'] == slot and 'url' not in reply
                    and reply['sequence'] == str(sequence) and reply['parts'] == 1 and not reply['resume'],
                    'unexpected plan')

        def save(peer, result, sequence, signed):
            start = time.monotonic_ns()
            row = result['record']['source']
            name = runtime + '-' + str(sequence) + '.bin'
            expected = b'/v2/ax' if row['revision'] == 3 else b'/v2/a'
            plan(peer, sequence, name, expected)
            require(len(self.events) == before + sequence - 1, 'request before approval')
            job = peer.command('confirm')
            eventually(lambda: any(j['id'] == job['id'] and j['state'] == 'complete' for j in peer.command('list')),
                       'tracked transfer')
            require(self.events[before:] == ['/v2/a', '/v2/ax', '/v2/a'][:sequence]
                    and (self.folder / name).read_bytes() == expected, 'unexpected transfer')
            print('tracked-transfer ' + json.dumps(dict(
                runtime=runtime, sequence=sequence, revision=row['revision'], tree=row['tree'], source=row['sha256'],
                payload=sha256(result['payloads'][runtime]).hexdigest(), signed=sha256(signed).hexdigest(),
                file=sha256(expected).hexdigest(), approve_save_us=(time.monotonic_ns()-start)//1000,
            ), separators=(',', ':')), flush=True)

        original, changed, restored = issue(first, 1), issue(second, 2), issue(first, 3, rollback=3)
        invoke('install', '-sha256', sha256(changed).hexdigest(), data=original, rejected=True)
        invoke('install', '-sha256', sha256(original).hexdigest(), data=original)
        check_stage(1, original)
        with self.connection() as peer:
            save(peer, first, 1, original)
            plan(peer, 1, runtime + '-stale.bin', b'/v2/a')
            invoke('install', data=bytes([changed[0] ^ 1]) + changed[1:], rejected=True)
            check_stage('tamper', original)
            invoke('install', data=changed)
            check_stage(2, changed)
            peer.send('confirm')
            require(peer.line() == 'jd2j: daemon returned HTTP 403' and peer.proc.wait(timeout=15) == 1,
                    'stale approval not denied')
        with self.connection() as peer:
            require(len(self.events) == before + 1 and not any(j['name'].endswith('-stale.bin')
                    for j in peer.command('list')), 'job from stale approval')
            save(peer, second, 2, changed)
            invoke('install', data=restored)
            invoke('install', data=changed, rejected=True)
            invoke('install', data=issue(second, 4), rejected=True)
            check_stage(3, restored)
            save(peer, first, 3, restored)
        print(f'tracked-update {runtime} approvals=3 stale=403 tamper=retained replay=denied recovery=3 '
              f'elapsed_us={(time.monotonic_ns()-started)//1000}', flush=True)
        return lambda: check_stage('current', restored)
