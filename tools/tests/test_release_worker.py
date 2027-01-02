"""Unit tests for the controlled release worker (privilege separation and integrity checks)."""
import gzip
import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from delivery_core import DeliveryError
import release_worker


def make_candidate_zip(version, commit, run_id, binary_bytes, quota=None, extra_member=None):
    buf = io.BytesIO()
    gz_buf = io.BytesIO()
    with gzip.GzipFile(fileobj=gz_buf, mode='wb', mtime=0) as gz:
        gz.write(binary_bytes)
    gz_bytes = gz_buf.getvalue()
    manifest = {
        'schema': 1,
        'kind': 'mile-ci-release-candidate',
        'version': version,
        'source_commit': commit,
        'workflow_run_id': run_id,
        'sha256': hashlib.sha256(binary_bytes).hexdigest(),
        'bytes': len(binary_bytes),
        'payload': 'sub2api.gz',
        'payload_sha256': hashlib.sha256(gz_bytes).hexdigest(),
        'payload_bytes': len(gz_bytes),
        'quota_tests': quota if quota is not None else {'passed': 166, 'skipped': 0, 'failed': 0},
        'migrations_count': 324,
        'migrations_sha256': 'a' * 64,
    }
    with zipfile.ZipFile(buf, 'w', zipfile.ZIP_DEFLATED) as zf:
        zf.writestr('manifest.json', json.dumps(manifest))
        zf.writestr('sub2api.gz', gz_bytes)
        if extra_member is not None:
            zf.writestr(extra_member[0], extra_member[1])
    return buf.getvalue(), manifest


class ReleaseWorkerTests(unittest.TestCase):
    def test_submit_and_stage_verifies_checksum_and_quota_gate(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / 'deploy'
            spool = Path(tmp) / 'spool'
            (root / 'releases').mkdir(parents=True)
            commit = 'a' * 40
            binary = b'fake-linux-elf-binary-payload'
            expected_sha = hashlib.sha256(binary).hexdigest()
            zip_bytes, _ = make_candidate_zip('0.2.25-mile.20261126.rc1', commit, 12345, binary)
            local_zip = Path(tmp) / 'candidate.zip'
            local_zip.write_bytes(zip_bytes)

            submitted = release_worker.submit_candidate(spool, '0.2.25-mile.20261126.rc1', commit, expected_sha, 12345)
            staged = release_worker.stage_from_submission(
                submitted['submission_file'], root, spool, 'huohua325/sub2api', '',
                local_zip=local_zip, run_preflight=False,
            )
            self.assertEqual(staged['status'], 'staged-awaiting-approval')
            self.assertEqual(staged['binary_sha256'], expected_sha)
            unpacked = Path(staged['release_dir']) / 'sub2api'
            self.assertEqual(unpacked.read_bytes(), binary)

            # Applying without explicit --approve must be refused.
            with self.assertRaises(DeliveryError):
                release_worker.apply_approved_release(staged['release_id'], root, spool, approve=False)

    def test_rejects_skipped_quota_tests_and_zip_slip(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / 'deploy'
            spool = Path(tmp) / 'spool'
            (root / 'releases').mkdir(parents=True)
            commit = 'b' * 40
            binary = b'binary'
            sha = hashlib.sha256(binary).hexdigest()

            bad_quota_zip, _ = make_candidate_zip(
                '0.2.25-mile.20261126.rc2', commit, 99, binary,
                quota={'passed': 10, 'skipped': 1, 'failed': 0},
            )
            bad_zip_path = Path(tmp) / 'bad-quota.zip'
            bad_zip_path.write_bytes(bad_quota_zip)
            sub = release_worker.submit_candidate(spool, '0.2.25-mile.20261126.rc2', commit, sha, 99)
            with self.assertRaises(DeliveryError):
                release_worker.stage_from_submission(
                    sub['submission_file'], root, spool, 'huohua325/sub2api', '',
                    local_zip=bad_zip_path, run_preflight=False,
                )

            slip_zip, _ = make_candidate_zip(
                '0.2.25-mile.20261126.rc3', commit, 100, binary,
                extra_member=('../escape.txt', b'bad'),
            )
            slip_path = Path(tmp) / 'slip.zip'
            slip_path.write_bytes(slip_zip)
            sub2 = release_worker.submit_candidate(spool, '0.2.25-mile.20261126.rc3', commit, sha, 100)
            with self.assertRaises(DeliveryError):
                release_worker.stage_from_submission(
                    sub2['submission_file'], root, spool, 'huohua325/sub2api', '',
                    local_zip=slip_path, run_preflight=False,
                )

    def test_ci_upgrade_policy_validates_and_enforces_zero_migration_preservation(self):
        from release_server import deploy

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / 'deploy'
            spool = Path(tmp) / 'spool'
            (root / 'bin').mkdir(parents=True)
            (root / 'releases').mkdir(parents=True)
            baseline_bin = root / 'bin' / 'sub2api'
            baseline_bin.write_bytes(b'old-production-binary')
            commit = 'c' * 40
            new_binary = b'new-ci-candidate-binary'
            new_sha = hashlib.sha256(new_binary).hexdigest()
            zip_bytes, manifest = make_candidate_zip('0.2.26-mile.20261130.rc1', commit, 777, new_binary)
            local_zip = Path(tmp) / 'candidate.zip'
            local_zip.write_bytes(zip_bytes)

            submitted = release_worker.submit_candidate(spool, '0.2.26-mile.20261130.rc1', commit, new_sha, 777)
            staged = release_worker.stage_from_submission(
                submitted['submission_file'], root, spool, 'huohua325/sub2api', '',
                local_zip=local_zip, run_preflight=False,
            )
            policy = release_worker.build_ci_upgrade_policy(staged)
            policy.validate(manifest)
            self.assertTrue(policy.can_rollback(None))

            tampered = dict(manifest, migrations_sha256='f' * 64)
            with self.assertRaises(DeliveryError):
                policy.validate(tampered)

            # Verify release_server.deploy accepts this CI candidate policy in plan mode.
            release_dir = Path(staged['release_dir'])
            manifest_on_disk = json.loads((release_dir / 'manifest.json').read_text(encoding='utf-8'))
            manifest_on_disk['baseline_sha256'] = hashlib.sha256(baseline_bin.read_bytes()).hexdigest()
            (release_dir / 'manifest.json').write_text(json.dumps(manifest_on_disk), encoding='utf-8')

            class FakeRuntime:
                def preflight(self):
                    return {'modes': ['shadow', 'shadow']}

            planned = deploy(root, release_dir, FakeRuntime(), apply=False, upgrade=policy)
            self.assertEqual(planned['status'], 'planned')

    def test_ci_upgrade_policy_supports_explicit_reviewed_additive_migrations(self):
        good_sum = '6' * 64
        parsed = release_worker.parse_allowed_additive_migrations([
            f'243_ollama_cloud_channel_monitor_provider.sql={good_sum}',
        ])
        self.assertEqual(parsed, {'243_ollama_cloud_channel_monitor_provider.sql': good_sum})

        for bad in ('no_equals', '../evil.sql=' + good_sum, 'bad.txt=' + good_sum, '243_x.sql=short'):
            with self.assertRaises(DeliveryError):
                release_worker.parse_allowed_additive_migrations([bad])

        commit = 'd' * 40
        binary = b'additive-migration-binary'
        sha = hashlib.sha256(binary).hexdigest()
        staged = {
            'version': '0.2.28-mile.20261211.rc1',
            'source_commit': commit,
            'workflow_run_id': 888,
            'binary_sha256': sha,
            'migrations_count': 325,
            'migrations_sha256': 'b' * 64,
        }
        manifest = {
            'schema': 1,
            'kind': 'mile-ci-release-candidate',
            'version': staged['version'],
            'source_commit': commit,
            'workflow_run_id': 888,
            'sha256': sha,
            'migrations_count': 325,
            'migrations_sha256': 'b' * 64,
            'migrations': {'243_ollama_cloud_channel_monitor_provider.sql': '7' * 64},
        }
        policy = release_worker.build_ci_upgrade_policy(staged, allowed_migrations=parsed)
        self.assertEqual(policy.contract['name'], 'mile-ci-additive-v1')
        self.assertEqual(policy.contract['database_migrations'], parsed)
        policy.validate(manifest)

        # Reject an allowed migration that is not actually present in the candidate manifest.
        missing_policy = release_worker.build_ci_upgrade_policy(
            staged, allowed_migrations={'999_not_in_manifest.sql': good_sum},
        )
        with self.assertRaises(DeliveryError):
            missing_policy.validate(manifest)
            self.assertEqual(planned['sha256'], new_sha)

            # Adding an unexpected migration during apply must be rejected by assert_preserved.
            base_snapshot = {
                'as_of': '2026-11-30T00:00:00Z',
                'clocks': [],
                'migrations': [{'filename': '252_channel_pricing_ultrafast_multiplier.sql', 'checksum': '1' * 64}],
                'immutable': {'anchors': []},
                'durable_ids': {},
                'requests': [],
                'access': [],
                'ultrafast_enabled': False,
                'fallback': {'api_fallback_policies': []},
                'account_standby': [],
                'channel_ultrafast': [],
                'experiment': {
                    'policy': {},
                    'experiment_quota_charges': [],
                    'experiment_quota_attempts': [],
                    'experiment_quota_settlement_events': [],
                    'usage': [],
                    'wallets': [],
                },
            }
            policy.assert_preserved(base_snapshot, base_snapshot)
            mutated = json.loads(json.dumps(base_snapshot))
            mutated['migrations'].append({'filename': '999_unexpected.sql', 'checksum': '2' * 64})
            with self.assertRaises(DeliveryError):
                policy.assert_preserved(base_snapshot, mutated)

            # A retry after a program-only rollback starts with the reviewed migration applied.
            retry = release_worker.build_ci_upgrade_policy(policy.expected, {'999_unexpected.sql': '2' * 64})
            retry.assert_preserved(base_snapshot, mutated)
            retry.assert_preserved(mutated, mutated)
            with self.assertRaises(DeliveryError):
                retry.assert_preserved(base_snapshot, base_snapshot)


if __name__ == '__main__':
    unittest.main()

