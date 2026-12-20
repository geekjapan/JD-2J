import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path('tools/m0/lab').resolve()))
import differential
import evaluate
import guard
import replay


class Lab(unittest.TestCase):
    def test_receiver_is_bound_to_the_current_input(self):
        case = {'key': 'value'}
        runtime = evaluate.Runtime(case, 0)
        self.assertEqual(runtime.invoke('string', case, 'key', None), 'value')
        for name in ('string', 'size', 'get', 'connection', 'code'):
            with self.assertRaisesRegex(ValueError, 'receiver'):
                runtime.invoke(name, dict(case), 'key', None)

    def test_guard_denies_host_and_root_user(self):
        with patch.object(guard.sys, 'platform', 'darwin'):
            with self.assertRaisesRegex(RuntimeError, 'non-root Linux lab'):
                guard.verify()
        with (
            patch.object(guard.sys, 'platform', 'linux'),
            patch.object(guard.Path, 'is_file', return_value=True),
            patch.object(guard.os, 'geteuid', return_value=0, create=True),
        ):
            with self.assertRaisesRegex(RuntimeError, 'non-root Linux lab'):
                guard.verify()

    def test_incomplete_equal_observations_are_not_success(self):
        missing = {k: {'requests': []} for k in replay.CASES}
        problems = differential.compare(missing, missing)
        self.assertEqual(problems, {k: ['unsupported'] for k in missing})
        unexpected = {k: dict(v, private_field='redaction-fixture') for k, v in missing.items()}
        self.assertNotIn('redaction-fixture', str(differential.compare(unexpected, {})))
        self.assertNotIn('private_field', str(differential.compare(unexpected, unexpected)))
        row = dict(links=None, requests=[], cookie=True, follow=False, error='not-found', retry_ms=None)
        invalid = {'missing-location': row}
        self.assertEqual(differential.compare(invalid, invalid)['missing-location'], ['unsupported'])

    def test_unapproved_ir_is_rejected_before_parsing(self):
        with tempfile.TemporaryDirectory() as folder:
            target = Path(folder) / 'changed.json'
            target.write_bytes(b'malformed')
            with self.assertRaisesRegex(ValueError, 'unapproved IR'):
                evaluate.load(target, None, None, {target.name: '0' * 64})

    def test_reject_bad_ir_and_preserve_java_product(self):
        string = ['STRING_LITERAL', '1:1', 'java.lang.String', 'abc']
        number = ['INT_LITERAL', '1:1', 'int', 2]
        flag = ['BOOLEAN_LITERAL', '1:1', 'boolean', True]
        for node in [
            ['SHELL', '1:1', ''],
            ['STRING_LITERAL', '', 'java.lang.String', 'x'],
            ['PLUS', '1:1', 'java.lang.String', string, number],
            ['METHOD_INVOCATION', '1:1', 'boolean', 'unknown', None],
            ['INT_LITERAL', '1:1', 'long', 2],
            ['INT_LITERAL', '1:1', 'int', 2**31],
            ['LONG_LITERAL', '1:1', 'long', -(2**63) - 1],
            ['IF', '1:1', '', number, ['BLOCK', '1:2', ''], None],
            ['EQUAL_TO', '1:1', 'boolean', number, flag],
            ['CONDITIONAL_OR', '1:1', 'boolean', flag, number],
            ['IDENTIFIER', '1:1', 'int', 'absent'],
            ['METHOD_INVOCATION', '1:1', 'java.lang.String', 'replace', string, [*string[:3], ''], string],
        ]:
            with self.assertRaises(ValueError):
                evaluate.validate(node)
        product = ['MULTIPLY', '1:1', 'int', number, ['INT_LITERAL', '1:1', 'int', 2**30]]
        evaluate.validate(product)
        self.assertEqual(evaluate.Runtime({}, 0).evaluate(product, {}), -(2**31))

    def test_local_variable_can_shadow_field_only_inside_block(self):
        literal = ['STRING_LITERAL', '1:1', 'java.lang.String', 'scoped']
        local = ['VARIABLE', '1:1', 'java.lang.String', 'br', literal]
        read = ['IDENTIFIER', '1:1', 'jd.http.Browser', 'br']
        body = ['BLOCK', '1:1', '', ['BLOCK', '1:1', '', local], ['RETURN', '1:1', '', read]]
        evaluate.validate(body)
        runtime = evaluate.Runtime({}, 0)
        self.assertIs(runtime.execute(([], body)), runtime)
        self.assertEqual(runtime.execute((['br'], body), 'argument'), 'argument')
        with self.assertRaisesRegex(ValueError, 'duplicate variable'):
            evaluate.validate(body, scope={'br'})

    def test_fixed_session_replay(self):
        completed = []

        def observe(case, server):
            self.assertTrue(all(prior.fileno() == -1 for prior in completed))
            completed.append(server)
            if case['job'] == 'host':
                return {}
            runtime = evaluate.Runtime(case, server.server_port)
            runtime.request(case['url'])
            self.assertEqual(runtime.response['code'], case['status'])
            self.assertTrue(runtime.result['cookie'])
            return runtime.result

        actual = replay.observe(observe)
        self.assertEqual(len(completed),len(replay.CASES))
        self.assertTrue(all(prior.fileno() == -1 for prior in completed))
        self.assertEqual(actual['rate-limit']['requests'], [['GET', '/start', False], ['GET', '/next', True]])
