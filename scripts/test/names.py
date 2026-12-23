"""Read the native window through AT-SPI and check the names that assistive technology receives.

Linux only. Needs the system Python with gi, the Atspi typelib and at-spi2-core. Uses synthetic loopback data only.
"""

import faulthandler
from http.server import ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from interface import channel, native_environment
from load import Fixture, Remote, revision
from native import DIGEST, Runner, TOTAL, require
from tools.distribution import ROOT, gui_environment

INNER = 'JD2J_NAMES'
FIELDS = {'省略時は自動': '保存名', '例 1048576': 'サイズ（バイト）', '64 桁（任意）': 'SHA-256'}
failed = []


def isolate():
    """Run again on a private bus: the accessibility service must not reach the desktop of the user."""
    dropped = ('NO_AT_BRIDGE', 'GTK_MODULES', 'WAYLAND_DISPLAY', 'DBUS_SESSION_BUS_ADDRESS')
    env = {k: v for k, v in os.environ.items() if k not in dropped}
    runtime = tempfile.mkdtemp(prefix='jd2j-')
    env.update({INNER: '1', 'XDG_RUNTIME_DIR': runtime, 'LANG': 'C.UTF-8'})
    try:
        return subprocess.call(['dbus-run-session', '--', sys.executable, __file__], env=env)
    finally:
        shutil.rmtree(runtime, ignore_errors=True)


def build(folder):
    base = ['go', 'build', '-trimpath', '-mod=readonly', '-buildvcs=false', '-ldflags', '-s -w', '-o']
    subprocess.run([*base, folder / 'daemon', './cmd/daemon'], check=True, cwd=ROOT, env=dict(gui_environment(), CGO_ENABLED='0'))
    subprocess.run([*base, folder / 'native', './frontend/native'], check=True, cwd=ROOT, env=gui_environment())


def wait(condition, message, seconds=20):
    end = time.monotonic() + seconds
    while True:
        try:
            value = condition()
        except GLib.Error:  # A rebuilt list can drop the row being read.
            value = None
        if value:
            return value
        require(time.monotonic() < end, message)
        time.sleep(0.1)


def fresh(node):
    # Atspi.set_cache_mask(NONE) does not return in libatspi 2.52, so each node drops its own cache.
    node.clear_cache_single()
    return node


def children(node):
    return [fresh(c) for c in map(fresh(node).get_child_at_index, range(node.get_child_count())) if c]


def descendants(node):
    for child in children(node):
        yield child
        if child.get_role_name() not in ('list box', 'combo box'):
            yield from descendants(child)


def application(pid):
    return next((a for a in children(Atspi.get_desktop(0)) if a.get_process_id() == pid and a.get_child_count()), None)


def text(node):
    return Atspi.Text.get_text(fresh(node), 0, Atspi.Text.get_character_count(node))


def row_names(row):
    for _ in range(5):  # An update can fall between the two reads.
        name, shown = fresh(row).get_name(), children(row)[0].get_name()
        if name == shown:
            break
        time.sleep(0.2)
    return name, shown


def check(what, ok, **seen):
    print(json.dumps(dict(check=what, ok=bool(ok), **seen), ensure_ascii=False), flush=True)
    if not ok:
        failed.append(what)


def inspect(app, url, daemon, runner):
    by_role = {}
    for node in descendants(app):
        by_role.setdefault(node.get_role_name(), []).append(node)
    button, queue = by_role['push button'][0], by_role['list box'][0]
    labels = {n.get_name(): n for n in by_role['label']}
    status, notice = labels['接続先'], labels['操作案内']

    def press(expected):
        wait(lambda: fresh(button).get_state_set().contains(Atspi.StateType.SENSITIVE), 'connection button disabled')
        require(Atspi.Action.do_action(button, 0), 'connection button not pressed')
        return wait(lambda: re.search(expected, text(status)), f'connection did not reach {expected}')

    def caption(state, expected):
        name = fresh(button).get_name()
        check(f'button {state}', name == expected, name=name, expected=expected)

    def connect():
        code = press('接続コード  ([A-Z2-7]{10})')[1]
        daemon.send(f'grant {code} admin')
        require(daemon.line() == 'ok', 'pairing rejected')
        wait(lambda: '管理者' in text(status), 'not connected')

    def check_row(step, state):
        row = wait(lambda: next((r for r in children(queue) if children(r)[0].get_name().startswith(state)), None), f'no row {state}')
        name, shown = row_names(row)
        check(f'row {step}', name == shown and name.endswith('held-row'), name=name, shown=shown)

    caption('disconnected', '接続')
    press('接続コード  [A-Z2-7]{10}')
    caption('requested', '申請を取り消す')
    press('未接続')
    message = text(notice)
    check('notice after cancelling a request', '取り消しました' in message and '切断' not in message, notice=message)
    connect()
    caption('connected', '切断')

    entries = {n.get_attributes().get('placeholder-text'): n for n in by_role['text']}
    for hint, expected in FIELDS.items():
        name, description = entries[hint].get_name(), entries[hint].get_description()
        check(f'field {expected}', name == expected and description == hint, name=name, description=description, hint=hint)

    remote = Remote(url, daemon)
    remote.add(runner.origin, 'held-row', size=TOTAL, sha256=DIGEST)
    check_row('running', '転送中')
    runner.server.cancelled.set()
    check_row('finished', '完了')

    press('未接続')
    caption('disconnected again', '接続')
    check('notice after disconnecting', '切断しました' in text(notice), notice=text(notice))
    connect()
    check_row('listed again', '完了')  # A new row. The ones above had their text replaced.


def main():
    print(json.dumps(dict(revision(ROOT), atspi='.'.join(map(str, Atspi.get_version())))), flush=True)
    with tempfile.TemporaryDirectory() as work:
        root = Path(work)
        build(root)
        faulthandler.dump_traceback_later(120, exit=True)  # A stuck accessibility call has no timeout of its own.
        folder = root / 'downloads'
        folder.mkdir(mode=0o700)
        server = ThreadingHTTPServer(('127.0.0.1', 0), Fixture)
        server.events, server.lock = [], threading.Lock()
        server.blocked, server.release, server.cancelled = (threading.Event() for _ in range(3))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        runner = Runner(root / 'daemon', root, server)
        env = dict(native_environment(runner), DBUS_SESSION_BUS_ADDRESS=os.environ['DBUS_SESSION_BUS_ADDRESS'])
        try:
            with channel([root / 'daemon', '-dir', folder, '-fixture-origin', runner.origin], folder, runner.env) as daemon:
                url = daemon.line()
                with channel([root / 'native', url], folder, env) as window:
                    require(window.line() == 'ready', 'native start')
                    inspect(wait(lambda: application(window.proc.pid), 'window not on the accessibility bus'), url, daemon, runner)
                daemon.send('stop')
                require(daemon.proc.wait(timeout=30) == 0, 'daemon exit')
        finally:
            server.release.set()
            server.cancelled.set()
    print('native-names: ' + ('FAIL ' + ', '.join(failed) if failed else 'PASS'), flush=True)
    return bool(failed)


if __name__ == '__main__':
    if INNER not in os.environ:
        sys.exit(isolate())
    import gi

    gi.require_version('Atspi', '2.0')
    from gi.repository import Atspi, GLib

    sys.exit(main())
