"""Pinned v0.2.34 merge plus the read-only admin usage monitor upgrade."""
import argparse
import copy
import json
import subprocess
from pathlib import Path

from delivery_core import DeliveryError
from release_server import DockerRuntime, assert_preserved, deploy, stage_release


BASELINE = "0ad4c871eb01c17927892fc1c49a2bbe83b73879"
UPSTREAM = "3fee6b9a2a942cf9af58c57712649ec4821e2df6"
SOURCE = "bd5e87a07613c8132328666a92caf84e8d0de15f"
MIGRATIONS = {
    "255_recreate_ops_alert_silences.sql": "e92f244ced97af590d110f01e118431499dec6e1e0fc8334991b21fb64b2d6c7",
}


def contract_for_release():
    return {
        "name": "upstream-v0234-usage-monitor-v1",
        "baseline_commit": BASELINE,
        "upstream_commit": UPSTREAM,
        "source_commit": SOURCE,
        "migrations": dict(MIGRATIONS),
    }


class UsageMonitorUpgrade:
    rollback_block_reason = "This release adds only the reviewed ops-alert migration. Keep the database and fix forward if rollback checks fail."

    def __init__(self, contract):
        if contract != contract_for_release():
            raise DeliveryError("Only the pinned v0.2.34 usage-monitor upgrade is supported")
        self.contract = contract

    def validate(self, manifest):
        if (
            manifest.get("backend_unchanged") is not False
            or manifest.get("upgrade_contract") != self.contract
            or manifest.get("baseline_commit") != BASELINE
            or manifest.get("source_commit") != SOURCE
        ):
            raise DeliveryError("Explicit pinned v0.2.34 usage-monitor manifest required")

    def assert_preserved(self, before, after):
        prior = {row["filename"]: row["checksum"] for row in before["migrations"]}
        added = [row for row in after["migrations"] if row["filename"] not in prior]
        added_checksums = {row["filename"]: row["checksum"] for row in added}
        if added_checksums:
            if added_checksums != MIGRATIONS:
                raise DeliveryError("Unexpected migration addition or checksum")
        else:
            # A retry can follow a program-only rollback after the database
            # already committed the migration. Accept that idempotent state
            # only when every reviewed migration is present with its runner
            # checksum. Any missing or changed checksum remains a failure.
            if any(prior.get(name) != checksum for name, checksum in MIGRATIONS.items()):
                raise DeliveryError("Reviewed migration missing or checksum mismatch")
        adjusted = copy.deepcopy(after)
        adjusted["migrations"] = [row for row in after["migrations"] if row["filename"] in prior]
        assert_preserved(before, adjusted)
        if before.get("access") != after.get("access"):
            raise DeliveryError("Existing groups, keys, grants, or routes changed")

    def can_rollback(self, runtime):
        return True


ACCESS_QUERY = """BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout='15s';
SELECT json_build_object(
 'groups',(SELECT COALESCE(json_agg(s ORDER BY s.id),'[]') FROM
   (SELECT id,platform,usage_kind,is_exclusive,status,subscription_type,force_openai_fast,
           model_allowlist,require_oauth_only FROM groups WHERE deleted_at IS NULL) s),
 'keys',(SELECT COALESCE(json_agg(s ORDER BY s.id),'[]') FROM
   (SELECT id,user_id,group_id FROM api_keys WHERE deleted_at IS NULL) s),
 'grants',(SELECT COALESCE(json_agg(s ORDER BY s.user_id,s.group_id),'[]') FROM
   (SELECT user_id,group_id FROM user_allowed_groups) s),
 'routes',(SELECT COALESCE(json_agg(s ORDER BY s.id),'[]') FROM composite_model_routes s)
);
COMMIT;"""


class UsageMonitorRuntime(DockerRuntime):
    def access_snapshot(self):
        command = [
            "docker", "exec", "-i", self.database, "psql", "-X", "-qAt",
            "-v", "ON_ERROR_STOP=1", "-U", self.db_env["POSTGRES_USER"],
            "-d", self.db_env["POSTGRES_DB"],
        ]
        return json.loads(subprocess.check_output(command, input=ACCESS_QUERY, text=True, timeout=25))

    def snapshot(self, as_of):
        result = super().snapshot(as_of)
        result["access"] = self.access_snapshot()
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["deploy"])
    parser.add_argument("--root", type=Path, default=Path("/opt/sub2api"))
    parser.add_argument("--release", type=Path, required=True)
    parser.add_argument("--stage", action="store_true")
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    manifest = json.loads((args.release / "manifest.json").read_text())
    policy = UsageMonitorUpgrade(manifest.get("upgrade_contract", {}))
    policy.validate(manifest)
    if args.stage:
        stage_release(args.root, args.release)
        return
    result = deploy(
        args.root,
        args.release,
        UsageMonitorRuntime(args.root, args.release),
        apply=args.apply,
        upgrade=policy,
    )
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
