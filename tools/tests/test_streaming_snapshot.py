"""Unit and disposable-PostgreSQL tests for constant-memory streaming snapshots."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time
import unittest
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from delivery_core import DeliveryError
import release_worker
from streaming_snapshot import (
    SNAPSHOT_MODE,
    StreamingCIUpgradeRuntime,
    assert_streaming_preserved,
    build_streaming_sql,
    consume_streaming_snapshot,
    extract_watermark,
)


def _line(tag, *fields):
    return '\t'.join([tag, *fields]) + '\n'


def _base_before_lines(charge_state='pending', charge_amount=None, usage_cost='0', anchor_used=100.0):
    req_settled = json.dumps({
        'id': 1, 'user_id': 3, 'purpose': 'openai', 'api_key_id': 10, 'account_id': 5,
        'started_at': '2026-12-16T00:00:00+00:00', 'completed_at': '2026-12-16T00:00:05+00:00',
        'weight': '1', 'points': '2.5', 'estimated_points': '2.5', 'state': 'settled',
    })
    req_pending = json.dumps({
        'id': 2, 'user_id': 3, 'purpose': 'openai', 'api_key_id': 10, 'account_id': 5,
        'started_at': '2026-12-16T00:01:00+00:00', 'completed_at': None,
        'weight': '1', 'points': '0', 'estimated_points': '1', 'state': 'pending',
    })
    settled_charge_imm = json.dumps({
        'id': 1, 'request_id': 'req-old', 'api_key_id': 31, 'user_id': 3, 'account_id': 15,
        'upstream_request_id': 'up-1', 'started_at': '2026-12-15T00:00:00+00:00',
        'state': 'settled', 'amount': '1.25',
    })
    pending_charge = json.dumps({
        'id': 2, 'request_id': 'req-pending', 'api_key_id': 31, 'user_id': 3, 'account_id': 15,
        'upstream_request_id': 'up-2', 'started_at': '2026-12-16T01:00:00+08:00',
        'state': charge_state, 'amount': charge_amount, 'billing_effects': {},
        'attempts': 1, 'next_retry_at': '2026-12-16T01:05:00+08:00', 'last_error': '', 'updated_at': 't0',
    })
    usage_old = json.dumps({
        'id': 10, 'request_id': 'req-old', 'api_key_id': 31,
        'input_cost': '1.25', 'total_cost': '1.25', 'actual_cost': '1.25', 'immutable_hash': 'h-old',
    })
    usage_pending = json.dumps({
        'id': 11, 'request_id': 'req-pending', 'api_key_id': 31,
        'input_cost': usage_cost, 'total_cost': usage_cost, 'actual_cost': usage_cost, 'immutable_hash': 'h-pend',
    })
    return [
        _line('J', 'immutable.anchors', json.dumps({
            'id': 3, 'created_at': '2026-10-01T00:00:00+00:00', 'purpose': 'experiment',
            'window_start': '2026-12-01T00:00:00+08:00', 'limit_amount': 500, 'used_amount': anchor_used, 'period': 'month',
        })),
        _line('H', 'personal_reset_requests', '{"request_row_id":1,"reset_id":"r1"}'),
        _line('J', 'clocks', json.dumps({'id': 3, 'purpose': 'openai', 'start': '2026-12-10T00:00:00+00:00', 'resets_at': '2026-12-17T00:00:00+00:00'})),
        _line('J', 'migrations', json.dumps({'filename': '273_experiment_async_admission.sql', 'checksum': 'a' * 64})),
        _line('J', 'access', json.dumps({'groups': [9], 'ultrafast_enabled': False})),
        _line('J', 'account_standby', '[]'),
        _line('J', 'channel_ultrafast', '[]'),
        _line('J', 'experiment.policy', json.dumps({'key': 'purpose_allowance_policy', 'value': '{}'})),
        _line('RM', '2026-12-16T00:05:00.000000+00:00'),
        _line('R', '550e8400-e29b-41d4-a716-446655440000'),
        _line('D', 'coding_quota_reservation_events', '200'),
        _line('D', 'coding_quota_billing_tasks', '300'),
        _line('Q', '1', 'settled', req_settled),
        _line('Q', '2', 'pending', req_pending),
        _line('EE', '50', json.dumps({'id': 50, 'charge_id': 1, 'amount': '1.25'})),
        _line('ET', '60', json.dumps([60, 'req-old', 31, 3, 15, '2026-12-15T00:00:00+00:00', '2026-12-15T00:00:00+00:00'])),
        _line('EC', '1', 'settled', settled_charge_imm),
        _line('EC', '2', charge_state, pending_charge),
        _line('EU', '10', '31', hashlib.md5(b'req-old').hexdigest(), usage_old),
        _line('EU', '11', '31', hashlib.md5(b'req-pending').hexdigest(), usage_pending),
    ]


class StreamingSnapshotUnitTests(unittest.TestCase):
    def test_ci_policy_accepts_retry_after_program_only_rollback(self):
        as_of = '2026-12-16T12:00:00+00:00'
        reviewed = {'276_a_notx.sql': 'b' * 64, '277_b.sql': 'c' * 64}
        staged = {'version': 'v', 'source_commit': 'd' * 40, 'workflow_run_id': 1, 'binary_sha256': 'e' * 64,
                  'migrations_count': 1, 'migrations_sha256': 'f' * 64}

        def check(applied_before, applied_after, allowed=reviewed):
            def lines(rows):
                return _base_before_lines() + [
                    _line('J', 'migrations', json.dumps({'filename': name, 'checksum': checksum}))
                    for name, checksum in rows.items()]
            before = consume_streaming_snapshot(lines(applied_before), as_of, watermark=None)
            # The after snapshot reports tracked charges and total counts separately.
            after_lines = []
            for line in lines(applied_after):
                tag, *fields = line.rstrip('\n').split('\t')
                if tag == 'RM':
                    continue
                if tag == 'EC':
                    after_lines.append(_line('ECP', fields[0], fields[2]))
                    if fields[1] != 'settled':
                        after_lines.append(_line('ECT', fields[2]))
                    continue
                after_lines.append(line)
            after_lines += [_line('C', name, count) for name, count in {
                'durable.coding_quota_reservations': '1', 'durable.coding_quota_reservation_events': '200',
                'durable.coding_quota_billing_tasks': '300', 'requests': '2', 'experiment.attempts': '60'}.items()]
            after = consume_streaming_snapshot(after_lines, as_of, watermark=extract_watermark(before))
            release_worker.build_ci_upgrade_policy(staged, allowed).assert_preserved(before, after)

        first = {'276_a_notx.sql': 'b' * 64}
        check({}, reviewed)            # first attempt
        check(reviewed, reviewed)      # everything was committed before the rollback
        check(first, reviewed)         # only part of it was committed
        rejected = {
            'missing': ({}, first, reviewed),
            'still missing on retry': (first, first, reviewed),
            'wrong checksum': ({}, {**reviewed, '277_b.sql': '0' * 64}, reviewed),
            'applied with another checksum': ({'276_a_notx.sql': '0' * 64}, {'276_a_notx.sql': '0' * 64}, first),
            'unreviewed addition on retry': (reviewed, {**reviewed, '999_x.sql': '0' * 64}, reviewed),
            'applied migration disappeared': (reviewed, first, reviewed),
            'applied migration changed': (first, {'276_a_notx.sql': '0' * 64}, first),
        }
        for name, args in rejected.items():
            with self.subTest(name), self.assertRaises(DeliveryError):
                check(*args)

    def test_streaming_preserves_additive_migration_and_valid_experiment_settlement(self):
        as_of = '2026-12-16T12:00:00+00:00'
        before = consume_streaming_snapshot(_base_before_lines(), as_of, watermark=None)
        wm = extract_watermark(before)
        self.assertEqual(before['snapshot_mode'], SNAPSHOT_MODE)
        self.assertEqual(wm['requests_mutable_ids'], [2])
        self.assertEqual(wm['charges_mutable_ids'], [2])

        # Build after lines where:
        # - migration 274 was added
        # - pending coding_quota_request #2 settled
        # - pending experiment charge #2 settled with immutable settlement event + usage cost + wallet update
        # - a new reservation/event/task was created after restart
        req_settled = json.dumps({
            'id': 1, 'user_id': 3, 'purpose': 'openai', 'api_key_id': 10, 'account_id': 5,
            'started_at': '2026-12-16T00:00:00+00:00', 'completed_at': '2026-12-16T00:00:05+00:00',
            'weight': '1', 'points': '2.5', 'estimated_points': '2.5', 'state': 'settled',
        })
        req_2_now_settled = json.dumps({
            'id': 2, 'user_id': 3, 'purpose': 'openai', 'api_key_id': 10, 'account_id': 5,
            'started_at': '2026-12-16T00:01:00+00:00', 'completed_at': '2026-12-16T12:00:02+00:00',
            'weight': '1', 'points': '1.0', 'estimated_points': '1', 'state': 'settled',
        })
        settled_charge_imm = json.dumps({
            'id': 1, 'request_id': 'req-old', 'api_key_id': 31, 'user_id': 3, 'account_id': 15,
            'upstream_request_id': 'up-1', 'started_at': '2026-12-15T00:00:00+00:00',
            'state': 'settled', 'amount': '1.25',
        })
        charge_2_settled = json.dumps({
            'id': 2, 'request_id': 'req-pending', 'api_key_id': 31, 'user_id': 3, 'account_id': 15,
            'upstream_request_id': 'up-2', 'started_at': '2026-12-16T01:00:00+08:00',
            'state': 'settled', 'amount': '3.5', 'billing_effects': {},
            'attempts': 2, 'next_retry_at': '2026-12-16T12:00:01+00:00', 'last_error': '', 'updated_at': 't1',
        })
        event_51 = json.dumps({
            'id': 51, 'charge_id': 2, 'request_id': 'req-pending', 'api_key_id': 31,
            'user_id': 3, 'account_id': 15, 'upstream_request_id': 'up-2',
            'started_at': '2026-12-16T01:00:00+08:00', 'previous_state': 'pending', 'previous_amount': None,
            'original_usage_costs': [], 'amount': '3.5', 'evidence_source': 'globalai-consume-log',
            'evidence_sha256': 'b' * 64, 'created_at': '2026-12-16T12:00:03+00:00',
        })
        usage_old = json.dumps({
            'id': 10, 'request_id': 'req-old', 'api_key_id': 31,
            'input_cost': '1.25', 'total_cost': '1.25', 'actual_cost': '1.25', 'immutable_hash': 'h-old',
        })
        usage_2_settled = json.dumps({
            'id': 11, 'request_id': 'req-pending', 'api_key_id': 31,
            'input_cost': '3.5', 'total_cost': '3.5', 'actual_cost': '3.5', 'immutable_hash': 'h-pend',
        })
        after_lines = [
            _line('J', 'immutable.anchors', json.dumps({
                'id': 3, 'created_at': '2026-10-01T00:00:00+00:00', 'purpose': 'experiment',
                'window_start': '2026-12-01T00:00:00+08:00', 'limit_amount': 500, 'used_amount': 103.5, 'period': 'month',
            })),
            _line('H', 'personal_reset_requests', '{"request_row_id":1,"reset_id":"r1"}'),
            _line('J', 'clocks', json.dumps({'id': 3, 'purpose': 'openai', 'start': '2026-12-10T00:00:00+00:00', 'resets_at': '2026-12-17T00:00:00+00:00'})),
            _line('J', 'migrations', json.dumps({'filename': '273_experiment_async_admission.sql', 'checksum': 'a' * 64})),
            _line('J', 'migrations', json.dumps({'filename': '274_coding_quota_account_weights.sql', 'checksum': 'c' * 64})),
            _line('J', 'access', json.dumps({'groups': [9], 'ultrafast_enabled': False})),
            _line('J', 'account_standby', '[]'),
            _line('J', 'channel_ultrafast', '[]'),
            _line('J', 'experiment.policy', json.dumps({'key': 'purpose_allowance_policy', 'value': '{}'})),
            _line('R', '550e8400-e29b-41d4-a716-446655440000'),
            _line('C', 'durable.coding_quota_reservations', '2'),
            _line('D', 'coding_quota_reservation_events', '200'),
            _line('C', 'durable.coding_quota_reservation_events', '205'),
            _line('D', 'coding_quota_billing_tasks', '300'),
            _line('C', 'durable.coding_quota_billing_tasks', '301'),
            _line('Q', '1', 'settled', req_settled),
            _line('Q', '2', 'settled', req_2_now_settled),
            _line('C', 'requests', '3'),
            _line('EE', '50', json.dumps({'id': 50, 'charge_id': 1, 'amount': '1.25'})),
            _line('EA', event_51),
            _line('ET', '60', json.dumps([60, 'req-old', 31, 3, 15, '2026-12-15T00:00:00+00:00', '2026-12-15T00:00:00+00:00'])),
            _line('C', 'experiment.attempts', '61'),
            _line('ECP', '1', settled_charge_imm),
            _line('ECP', '2', '{"ignored_because_mutable":true}'),
            _line('ECT', charge_2_settled),
            _line('EU', '10', '31', hashlib.md5(b'req-old').hexdigest(), usage_old),
            _line('EU', '11', '31', hashlib.md5(b'req-pending').hexdigest(), usage_2_settled),
        ]
        after = consume_streaming_snapshot(after_lines, as_of, watermark=wm)
        allowed = {'274_coding_quota_account_weights.sql': 'c' * 64}
        assert_streaming_preserved(before, after, allowed)

        # Reject wrong migration allowlist
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, after, {})

        # Reject tampering with settled coding_quota_requests row #1 (even changing state)
        tampered_req = json.loads(json.dumps(after))
        tampered_req['requests_digest']['settled_sha256'] = '0' * 64
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, tampered_req, allowed)

        # Reject tampering with settled experiment charge
        tampered_ch = json.loads(json.dumps(after))
        tampered_ch['experiment']['charges_digest']['settled_sha256'] = '0' * 64
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, tampered_ch, allowed)

        # Reject tampering with settled usage
        tampered_u = json.loads(json.dumps(after))
        tampered_u['experiment']['usage_digest']['settled_sha256'] = '0' * 64
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, tampered_u, allowed)

        # Reject unexplained charge settlement (remove added_settlement_events)
        unexplained = json.loads(json.dumps(after))
        unexplained['experiment']['added_settlement_events'] = []
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, unexplained, allowed)

        # Reject mismatched watermark
        bad_wm = json.loads(json.dumps(after))
        bad_wm['watermark_ref']['requests_max_id'] = 999
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, bad_wm, allowed)

        # Policy integration via build_ci_upgrade_policy
        policy = release_worker.build_ci_upgrade_policy(
            {
                'version': '0.2.28-test', 'source_commit': 'a' * 40, 'workflow_run_id': 1,
                'binary_sha256': 'b' * 64, 'migrations_count': 326, 'migrations_sha256': 'd' * 64,
            },
            allowed_migrations=allowed,
        )
        policy.assert_preserved(before, after)


@unittest.skipUnless(os.environ.get('RUN_DELIVERY_POSTGRES') == '1', 'Set RUN_DELIVERY_POSTGRES=1 for disposable PostgreSQL')
class StreamingSnapshotPostgresTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.name = 'mile-stream-test-' + uuid.uuid4().hex[:10]
        if not shutil.which('docker'):
            raise RuntimeError('Docker is required for disposable PostgreSQL test')
        subprocess.run([
            'docker', 'run', '-d', '--name', cls.name, '--tmpfs', '/var/lib/postgresql',
            '-e', 'POSTGRES_USER=delivery_test', '-e', 'POSTGRES_DB=delivery_test',
            '-e', 'POSTGRES_PASSWORD=local_test_only', 'postgres:18-alpine',
        ], check=True, stdout=subprocess.DEVNULL, timeout=60)
        cls.addClassCleanup(lambda: subprocess.run(['docker', 'rm', '-f', cls.name], check=True, stdout=subprocess.DEVNULL, timeout=30))
        cls.env = {'POSTGRES_USER': 'delivery_test', 'POSTGRES_DB': 'delivery_test'}
        for _ in range(40):
            p = subprocess.run(['docker', 'exec', cls.name, 'pg_isready', '-h', '127.0.0.1', '-U', 'delivery_test', '-d', 'delivery_test'], capture_output=True)
            if p.returncode == 0:
                break
            time.sleep(0.25)
        else:
            raise RuntimeError('Disposable PostgreSQL did not become ready')

    @classmethod
    def sql(cls, text):
        return subprocess.check_output(
            ['docker', 'exec', '-i', cls.name, 'psql', '-X', '-qAt', '-v', 'ON_ERROR_STOP=1',
             '-U', cls.env['POSTGRES_USER'], '-d', cls.env['POSTGRES_DB']],
            input=text, text=True, timeout=30,
        )

    def test_real_postgres_streaming_snapshot_detects_tamper_and_accepts_migration_274(self):
        self.sql("""
        CREATE TABLE users(id bigint PRIMARY KEY, created_at timestamptz, deleted_at timestamptz);
        CREATE TABLE user_purpose_allowances(user_id bigint, purpose text, window_start timestamptz, limit_amount numeric, used_amount numeric, period text);
        CREATE TABLE coding_quota_reset_events(id text PRIMARY KEY, status text, effective_at timestamptz);
        CREATE TABLE coding_quota_corrections(id bigint, delta numeric);
        CREATE TABLE coding_quota_reconciliations(id bigint);
        CREATE TABLE scoped_admin_api_keys(id bigint, policy jsonb, enabled bool, revoked_at timestamptz, deleted_at timestamptz, expires_at timestamptz, allowed_ips jsonb, created_by bigint);
        CREATE TABLE coding_quota_capacity_events(id text);
        CREATE TABLE personal_quota_resets(id text);
        CREATE TABLE personal_quota_reset_requests(request_row_id bigint, reset_id text);
        CREATE TABLE coding_quota_reservations(id text PRIMARY KEY, started_at timestamptz);
        CREATE TABLE coding_quota_reservation_events(id bigint PRIMARY KEY);
        CREATE TABLE coding_quota_billing_tasks(id bigint PRIMARY KEY);
        CREATE TABLE coding_quota_async_jobs(job_id text, user_id bigint, api_key_id bigint, reservation_id bigint);
        CREATE TABLE schema_migrations(filename text PRIMARY KEY, checksum text, applied_at timestamptz DEFAULT NOW());
        CREATE TABLE coding_quota_requests(id bigint PRIMARY KEY, user_id bigint, purpose text, api_key_id bigint, account_id bigint, started_at timestamptz, completed_at timestamptz, weight numeric, points numeric, estimated_points numeric, state text, metering_source text DEFAULT 'official');
        CREATE TABLE groups(id bigint PRIMARY KEY, name text, platform text, usage_kind text, is_exclusive bool, status text, subscription_type text, force_openai_fast bool, model_allowlist jsonb, require_oauth_only bool, deleted_at timestamptz);
        CREATE TABLE composite_model_routes(id bigint PRIMARY KEY, group_id bigint);
        CREATE TABLE api_keys(id bigint PRIMARY KEY, user_id bigint, group_id bigint, status text, deleted_at timestamptz);
        CREATE TABLE user_allowed_groups(user_id bigint, group_id bigint);
        CREATE TABLE settings(key text PRIMARY KEY, value text);
        CREATE TABLE accounts(id bigint PRIMARY KEY, extra jsonb, deleted_at timestamptz);
        CREATE TABLE channel_model_pricing(id bigint PRIMARY KEY, ultrafast_multiplier numeric);
        CREATE TABLE api_fallback_policies(id bigint PRIMARY KEY, enabled bool, config jsonb);
        CREATE TABLE api_fallback_policy_versions(id bigint PRIMARY KEY, config jsonb);
        CREATE TABLE api_fallback_attempts(id bigint PRIMARY KEY);
        CREATE TABLE api_fallback_events(id bigint PRIMARY KEY);
        CREATE TABLE experiment_quota_charges(
            id bigint PRIMARY KEY, request_id text, api_key_id bigint, user_id bigint, account_id bigint,
            upstream_request_id text, started_at timestamptz, amount numeric, state text,
            billing_effects jsonb, attempts int, next_retry_at timestamptz, last_error text, updated_at timestamptz
        );
        CREATE TABLE experiment_quota_attempts(
            id bigint PRIMARY KEY, request_id text, api_key_id bigint, user_id bigint, account_id bigint,
            started_at timestamptz, created_at timestamptz
        );
        CREATE TABLE experiment_quota_settlement_events(
            id bigint PRIMARY KEY, charge_id bigint, request_id text, api_key_id bigint, user_id bigint, account_id bigint,
            upstream_request_id text, started_at timestamptz, previous_state text, previous_amount numeric,
            original_usage_costs jsonb, amount numeric, evidence_source text, evidence_sha256 text, created_at timestamptz
        );
        CREATE TABLE usage_logs(
            id bigint PRIMARY KEY, request_id text, api_key_id bigint, input_cost numeric,
            total_cost numeric, actual_cost numeric, input_tokens int, created_at timestamptz
        );
        CREATE FUNCTION coding_quota_audit_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
            BEGIN RAISE EXCEPTION 'append-only'; END $$;

        INSERT INTO users VALUES (3, '2026-10-01T00:00:00Z', NULL);
        INSERT INTO user_purpose_allowances VALUES (3, 'experiment', '2026-12-01T00:00:00+08:00', 500, 100, 'month');
        INSERT INTO coding_quota_reset_events VALUES ('evt-1', 'confirmed', '2026-12-10T00:00:00Z');
        INSERT INTO schema_migrations VALUES ('273_experiment_async_admission.sql', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa');
        INSERT INTO groups VALUES (9, 'Codex', 'openai', 'coding', false, 'active', 'standard', false, '[]'::jsonb, true, NULL);
        INSERT INTO settings VALUES ('purpose_allowance_policy', '{}');
        INSERT INTO coding_quota_reservations SELECT '550e8400-e29b-41d4-a716-' || lpad(i::text, 12, '0'), '2026-12-12T00:00:00Z'::timestamptz + (i || ' microseconds')::interval FROM generate_series(1, 5000) i;
        INSERT INTO coding_quota_reservation_events SELECT generate_series(1, 10000);
        INSERT INTO coding_quota_billing_tasks SELECT generate_series(1, 5000);
        INSERT INTO personal_quota_reset_requests SELECT i, 'pr-1' FROM generate_series(1, 2000) i;
        INSERT INTO coding_quota_requests
            SELECT i, 3, 'openai', 10, 5, '2026-12-12T00:00:00Z', '2026-12-12T00:00:01Z', 1, 0.25, 0.25, 'settled', 'official'
            FROM generate_series(1, 5000) i;
        INSERT INTO coding_quota_requests VALUES (5001, 3, 'openai', 10, 5, '2026-12-16T00:00:00Z', NULL, 1, 0, 0.5, 'pending', 'official');
        INSERT INTO experiment_quota_charges
            SELECT i, 'req-' || i, 31, 3, 15, 'up-' || i, '2026-12-12T00:00:00Z', 1.5, 'settled', '{}', 1, NOW(), '', NOW()
            FROM generate_series(1, 2000) i;
        INSERT INTO experiment_quota_charges VALUES (2001, 'req-pending', 31, 3, 15, 'up-p', '2026-12-16T00:00:00Z', NULL, 'pending', '{}', 0, NOW(), '', NOW());
        INSERT INTO experiment_quota_attempts
            SELECT i, 'req-' || i, 31, 3, 15, '2026-12-12T00:00:00Z', '2026-12-12T00:00:00Z'
            FROM generate_series(1, 2000) i;
        INSERT INTO experiment_quota_settlement_events
            SELECT i, i, 'req-' || i, 31, 3, 15, 'up-' || i, '2026-12-12T00:00:00Z', 'pending', NULL, '[]', 1.5, 'src', repeat('d', 64), '2026-12-12T00:00:05Z'
            FROM generate_series(1, 2000) i;
        INSERT INTO usage_logs
            SELECT i, 'req-' || i, 31, 1.5, 1.5, 1.5, 100, '2026-12-12T00:00:00Z'
            FROM generate_series(1, 2000) i;
        INSERT INTO usage_logs VALUES (2001, 'req-pending', 31, 0, 0, 0, 200, '2026-12-16T00:00:00Z');
        """)

        runtime = object.__new__(StreamingCIUpgradeRuntime)
        runtime.database = self.name
        runtime.db_env = self.env
        runtime._before_watermark = None
        as_of = '2026-12-16T12:00:00+00:00'

        before = runtime.snapshot(as_of)
        # Compact JSON proof: even with 28,000+ rows, snapshot JSON stays tiny!
        self.assertLess(len(json.dumps(before)), 20000)

        # Apply real migration 274 + legitimate pending settlement + new reservation row
        root = Path(__file__).resolve().parents[2]
        mig_path = root / 'backend/migrations/274_coding_quota_account_weights.sql'
        mig_raw = mig_path.read_text(encoding='utf-8')
        mig_db_sum = hashlib.sha256(mig_raw.strip().encode('utf-8')).hexdigest()
        self.sql(mig_raw)
        self.sql(f"INSERT INTO schema_migrations VALUES ('274_coding_quota_account_weights.sql', '{mig_db_sum}');")
        self.sql("""
        INSERT INTO coding_quota_reservations VALUES ('00000000-0000-0000-0000-000000000001', '2026-12-16T12:00:01Z');
        UPDATE coding_quota_requests SET state='settled', points=0.5, completed_at='2026-12-16T12:00:02Z' WHERE id=5001;
        INSERT INTO experiment_quota_settlement_events VALUES
            (2001, 2001, 'req-pending', 31, 3, 15, 'up-p', '2026-12-16T00:00:00Z', 'pending', NULL, '[]', 2.5, 'globalai', repeat('e', 64), '2026-12-16T12:00:05Z');
        UPDATE experiment_quota_charges SET state='settled', amount=2.5, attempts=2 WHERE id=2001;
        UPDATE usage_logs SET input_cost=2.5, total_cost=2.5, actual_cost=2.5 WHERE id=2001;
        UPDATE user_purpose_allowances SET used_amount=used_amount+2.5 WHERE user_id=3 AND purpose='experiment';
        """)

        after = runtime.snapshot(as_of)
        allowed = {'274_coding_quota_account_weights.sql': mig_db_sum}
        assert_streaming_preserved(before, after, allowed)

        # Tamper 1 bit on settled coding_quota_requests row #1 -> must fail closed!
        self.sql("UPDATE coding_quota_requests SET points = 0.26 WHERE id = 1;")
        bad_after = runtime.snapshot(as_of)
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, bad_after, allowed)
        self.sql("UPDATE coding_quota_requests SET points = 0.25 WHERE id = 1;")

        # Tamper 1 token on settled usage_logs row #1 -> must fail closed!
        self.sql("UPDATE usage_logs SET input_tokens = 101 WHERE id = 1;")
        bad_usage = runtime.snapshot(as_of)
        with self.assertRaises(DeliveryError):
            assert_streaming_preserved(before, bad_usage, allowed)


if __name__ == '__main__':
    unittest.main()
