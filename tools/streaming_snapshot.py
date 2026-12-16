"""Constant-memory streaming SHA-256 MVCC snapshot and preservation verifier.

Provides identical persistence guarantees to the full-row snapshot (single
REPEATABLE READ READ ONLY transaction covering every durable quota, reset,
correction, reservation, billing task, experiment charge/attempt/settlement,
usage_logs, access, standby, and pricing table) while using O(1) RAM for large
append-only and already-settled tables instead of materializing millions of
Python dicts in memory.
"""
import copy
from decimal import Decimal
import hashlib
import json
import re
import subprocess

from delivery_core import DeliveryError, json_hash
from experiment_accounting_upgrade import (
    CHARGE_RETRY_FIELDS,
    USAGE_COST_FIELDS,
    _amount,
    _indexed,
    _instant,
    _same_time,
    _wallet_start,
)
from quota_snapshot import stream_rows
from upstream_v0225_upgrade import UpstreamV0225Runtime

SNAPSHOT_MODE = 'streaming-digest-v1'
DURABLE_ID_TABLES = (
    'coding_quota_reservation_events',
    'coding_quota_billing_tasks',
)
SMALL_IMMUTABLE_KEYS = (
    'reset_events',
    'corrections',
    'reconciliations',
    'anchors',
    'admin_key_policies',
    'capacity_events',
    'personal_resets',
)
EMPTY_SHA256 = hashlib.sha256().hexdigest()


def _feed(hasher, text):
    raw = text.encode('utf-8')
    hasher.update(f'{len(raw)}:'.encode('ascii'))
    hasher.update(raw)
    hasher.update(b'\n')


def _int_or_none(value):
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, int):
        raise DeliveryError('Watermark ID must be an integer or null')
    return value


def _int_list(values):
    out = []
    for item in values or ():
        if isinstance(item, bool) or not isinstance(item, int):
            raise DeliveryError('Watermark ID list must contain only integers')
        out.append(item)
    return out


def extract_watermark(before):
    """Extract strictly typed watermarks from a `before` streaming snapshot."""
    if before.get('snapshot_mode') != SNAPSHOT_MODE:
        raise DeliveryError('Expected streaming-digest-v1 snapshot for watermark extraction')
    exp = before['experiment']
    return {
        'durable_max_ids': {
            table: _int_or_none(before['durable_digests'][table]['max_id'])
            for table in DURABLE_ID_TABLES
        },
        'reservations_max_started_at': (
            _instant(before['reservations_digest']['max_started_at']).isoformat()
            if before['reservations_digest']['max_started_at'] is not None else None
        ),
        'requests_max_id': _int_or_none(before['requests_digest']['max_id']),
        'requests_mutable_ids': _int_list(before['requests_digest']['mutable_ids']),
        'settlement_events_max_id': _int_or_none(exp['settlement_events_digest']['max_id']),
        'attempts_max_id': _int_or_none(exp['attempts_digest']['max_id']),
        'charges_max_id': _int_or_none(exp['charges_digest']['max_id']),
        'charges_mutable_ids': _int_list(exp['charges_digest']['mutable_ids']),
        'charges_mutable_keys': [
            [str(pair[0]), int(pair[1])] for pair in exp['charges_digest']['mutable_keys']
        ],
        'usage_max_id': _int_or_none(exp['usage_digest']['max_id']),
    }


def build_streaming_sql(stamp, tables, watermark=None):
    """Build one REPEATABLE READ READ ONLY SQL script for streaming verification."""
    from api_fallback_upgrade import TABLES as FALLBACK_TABLES
    from upstream_additive_upgrade import ACCESS_QUERY

    names = set(tables)
    wm = watermark
    sql = [
        "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;",
        "SET LOCAL statement_timeout='120s';",
        "SET LOCAL jit=off;",
    ]

    # 1. Small verbatim immutable tables (same queries as quota_snapshot.py).
    small_immutable = {
        'reset_events': "SELECT * FROM coding_quota_reset_events WHERE status='confirmed'",
        'corrections': 'SELECT * FROM coding_quota_corrections',
        'reconciliations': 'SELECT * FROM coding_quota_reconciliations',
        'anchors': (
            "SELECT u.id,u.created_at,a.purpose,a.window_start,a.limit_amount,a.used_amount,a.period "
            "FROM users u LEFT JOIN user_purpose_allowances a ON a.user_id=u.id WHERE u.deleted_at IS NULL"
        ),
        'admin_key_policies': (
            'SELECT id,policy::text,enabled,revoked_at,deleted_at,expires_at,allowed_ips::text,created_by '
            'FROM scoped_admin_api_keys'
        ),
    }
    if 'coding_quota_capacity_events' in names:
        small_immutable['capacity_events'] = 'SELECT * FROM coding_quota_capacity_events'
    if 'personal_quota_resets' in names:
        small_immutable['personal_resets'] = 'SELECT * FROM personal_quota_resets'
    for key, query in small_immutable.items():
        sql.append(f"SELECT 'J\timmutable.{key}\t' || to_jsonb(s)::text FROM ({query}) s;")

    # 2. Hashed append-only personal_quota_reset_requests (can have 50k+ rows).
    if 'personal_quota_reset_requests' in names:
        sql.append(
            "SELECT 'H\tpersonal_reset_requests\t' || to_jsonb(s)::text "
            "FROM personal_quota_reset_requests s ORDER BY request_row_id, reset_id;"
        )

    # 3. Fixed-reference 168h clocks and schema_migrations.
    clocks = f"""WITH anchors AS (
      SELECT u.id,p.purpose,GREATEST(COALESCE(a.window_start,u.created_at),
       CASE WHEN p.purpose='openai' THEN COALESCE((SELECT MAX(effective_at) FROM coding_quota_reset_events
        WHERE status='confirmed' AND effective_at<='{stamp}'::timestamptz),'-infinity'::timestamptz)
        ELSE '-infinity'::timestamptz END) AS anchor
      FROM users u CROSS JOIN(VALUES('openai'),('grok')) p(purpose)
      LEFT JOIN user_purpose_allowances a ON a.user_id=u.id AND a.purpose=p.purpose WHERE u.deleted_at IS NULL
     ), windows AS (
      SELECT *,anchor+FLOOR(GREATEST(EXTRACT(EPOCH FROM('{stamp}'::timestamptz-anchor)),0)/604800)*INTERVAL '168 hours' AS start FROM anchors
     ) SELECT id,purpose,start,start+INTERVAL '168 hours' AS resets_at FROM windows ORDER BY id,purpose"""
    sql.append(f"SELECT 'J\tclocks\t' || to_jsonb(s)::text FROM ({clocks}) s;")
    sql.append("SELECT 'J\tmigrations\t' || to_jsonb(s)::text FROM (SELECT * FROM schema_migrations ORDER BY filename) s;")

    # 4. Access, account_standby, channel_ultrafast, fallback, experiment.policy (all small, same MVCC snapshot).
    if {'groups', 'api_keys', 'user_allowed_groups', 'composite_model_routes'}.issubset(names):
        access = ACCESS_QUERY[ACCESS_QUERY.index('SELECT json_build_object('):].rsplit('COMMIT;', 1)[0].strip().removesuffix(';')
        sql.append("SELECT 'J\taccess\t' || (t.value::jsonb)::text FROM (" + access + ') AS t(value);')
    if 'accounts' in names:
        sql.append(
            "SELECT 'J\taccount_standby\t' || COALESCE(json_agg(json_build_array(id, extra->'coding_standby_group_ids') ORDER BY id), '[]'::json)::jsonb::text "
            "FROM accounts WHERE deleted_at IS NULL AND extra ? 'coding_standby_group_ids' "
            "AND extra->'coding_standby_group_ids' <> '[]'::jsonb;"
        )
    if 'channel_model_pricing' in names:
        sql.append(
            "SELECT 'J\tchannel_ultrafast\t' || COALESCE(json_agg(json_build_array(id, to_jsonb(p)->'ultrafast_multiplier') ORDER BY id), '[]'::json)::jsonb::text "
            "FROM channel_model_pricing p WHERE to_jsonb(p)->>'ultrafast_multiplier' IS NOT NULL;"
        )
    for table in FALLBACK_TABLES:
        if table in names:
            sql.append(f"SELECT 'J\tfallback.{table}\t' || to_jsonb(t)::text FROM {table} t ORDER BY to_jsonb(t)::text;")
    if 'api_fallback_attempts' in names:
        sql.append(
            "SELECT 'J\tfallback.api_fallback_requests\t' || to_jsonb(q)::text "
            "FROM coding_quota_requests q WHERE metering_source='api_fallback' ORDER BY id;"
        )
    if 'settings' in names:
        sql.append(
            "SELECT 'J\texperiment.policy\t' || json_build_object('key',key,'value',value)::text "
            "FROM settings WHERE key IN ('purpose_allowance_policy','experiment_async_admission_policy') ORDER BY key;"
        )

    # 5. Durable ID tables (streamed bigint IDs -> SHA-256 in O(1) RAM),
    # coding_quota_reservations (text UUID IDs watermarked by immutable started_at), and async jobs.
    for table in DURABLE_ID_TABLES:
        if wm is None:
            sql.append(f"SELECT 'D\t{table}\t' || id::text FROM {table} ORDER BY id;")
        else:
            max_id = _int_or_none(wm['durable_max_ids'][table])
            if max_id is not None:
                sql.append(f"SELECT 'D\t{table}\t' || id::text FROM {table} WHERE id <= {max_id} ORDER BY id;")
            sql.append(f"SELECT 'C\tdurable.{table}\t' || count(*)::text FROM {table};")
    if wm is None:
        sql.append(
            "SELECT 'RM\t' || COALESCE(to_char(MAX(started_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"+00:00\"'), '') "
            "FROM coding_quota_reservations;"
        )
        sql.append("SELECT 'R\t' || id FROM coding_quota_reservations ORDER BY id;")
    else:
        res_max_ts = wm['reservations_max_started_at']
        if res_max_ts is not None:
            ts = _instant(res_max_ts).isoformat()
            sql.append(
                f"SELECT 'R\t' || id FROM coding_quota_reservations "
                f"WHERE (started_at IS NULL OR started_at <= '{ts}'::timestamptz) ORDER BY id;"
            )
        sql.append("SELECT 'C\tdurable.coding_quota_reservations\t' || count(*)::text FROM coding_quota_reservations;")
    sql.append(
        "SELECT 'J\tdurable_async_jobs\t' || to_jsonb(concat_ws(':',job_id,user_id,api_key_id,reservation_id))::text "
        "FROM coding_quota_async_jobs ORDER BY job_id,user_id,api_key_id;"
    )

    # 6. coding_quota_requests (streamed canonical rows -> all_ids hash + settled hash + mutable_ids).
    req_json = (
        "json_build_object('id',id,'user_id',user_id,'purpose',purpose,'api_key_id',api_key_id,"
        "'account_id',account_id,'started_at',started_at,'completed_at',completed_at,"
        "'weight',weight::text,'points',points::text,'estimated_points',estimated_points::text,'state',state)::text"
    )
    if wm is None:
        sql.append(f"SELECT 'Q\t' || id::text || '\t' || state || '\t' || {req_json} FROM coding_quota_requests ORDER BY id;")
    else:
        req_max = _int_or_none(wm['requests_max_id'])
        if req_max is not None:
            sql.append(
                f"SELECT 'Q\t' || id::text || '\t' || state || '\t' || {req_json} "
                f"FROM coding_quota_requests WHERE id <= {req_max} ORDER BY id;"
            )
        sql.append("SELECT 'C\trequests\t' || count(*)::text FROM coding_quota_requests;")

    # 7. Experiment settlement events (streamed BEFORE usage so added_event_keys are known).
    if 'experiment_quota_settlement_events' in names:
        if wm is None:
            sql.append(
                "SELECT 'EE\t' || id::text || '\t' || to_jsonb(t)::text "
                "FROM experiment_quota_settlement_events t ORDER BY id;"
            )
        else:
            ev_max = _int_or_none(wm['settlement_events_max_id'])
            if ev_max is not None:
                sql.append(
                    f"SELECT 'EE\t' || id::text || '\t' || to_jsonb(t)::text "
                    f"FROM experiment_quota_settlement_events t WHERE id <= {ev_max} ORDER BY id;"
                )
                sql.append(
                    f"SELECT 'EA\t' || to_jsonb(t)::text "
                    f"FROM experiment_quota_settlement_events t WHERE id > {ev_max} ORDER BY id;"
                )
            else:
                sql.append(
                    "SELECT 'EA\t' || to_jsonb(t)::text "
                    "FROM experiment_quota_settlement_events t ORDER BY id;"
                )

    # 8. Experiment attempts (immutable identity columns hashed in O(1) RAM).
    if 'experiment_quota_attempts' in names:
        att_expr = "json_build_array(id,request_id,api_key_id,user_id,account_id,started_at,created_at)::text"
        if wm is None:
            sql.append(f"SELECT 'ET\t' || id::text || '\t' || {att_expr} FROM experiment_quota_attempts ORDER BY id;")
        else:
            att_max = _int_or_none(wm['attempts_max_id'])
            if att_max is not None:
                sql.append(
                    f"SELECT 'ET\t' || id::text || '\t' || {att_expr} "
                    f"FROM experiment_quota_attempts WHERE id <= {att_max} ORDER BY id;"
                )
            sql.append("SELECT 'C\texperiment.attempts\t' || count(*)::text FROM experiment_quota_attempts;")

    # 9. Experiment charges (settled immutable+state+amount hashed; pending/unresolved & new rows verbatim).
    if 'experiment_quota_charges' in names:
        imm_charge = "(to_jsonb(t) - ARRAY['attempts','next_retry_at','last_error','updated_at'])::text"
        if wm is None:
            sql.append(
                f"SELECT 'EC\t' || id::text || '\t' || state || '\t' || "
                f"CASE WHEN state='settled' THEN {imm_charge} ELSE to_jsonb(t)::text END "
                "FROM experiment_quota_charges t ORDER BY id;"
            )
        else:
            ch_max = _int_or_none(wm['charges_max_id'])
            mut_ids = _int_list(wm['charges_mutable_ids'])
            if ch_max is not None:
                sql.append(
                    f"SELECT 'ECP\t' || id::text || '\t' || {imm_charge} "
                    f"FROM experiment_quota_charges t WHERE id <= {ch_max} ORDER BY id;"
                )
            clauses = []
            if ch_max is not None:
                clauses.append(f'id > {ch_max}')
            else:
                clauses.append('TRUE')
            if mut_ids:
                clauses.append('id IN (' + ','.join(str(i) for i in mut_ids) + ')')
            sql.append(
                "SELECT 'ECT\t' || to_jsonb(t)::text FROM experiment_quota_charges t "
                f"WHERE {' OR '.join(clauses)} ORDER BY id;"
            )

        # 10. Experiment usage_logs matching charges (settled rows hashed; mutable-key rows verbatim).
        usage_json = (
            "json_build_object('id',u.id,'request_id',u.request_id,'api_key_id',u.api_key_id,"
            "'input_cost',u.input_cost::text,'total_cost',u.total_cost::text,'actual_cost',u.actual_cost::text,"
            "'immutable_hash',md5((to_jsonb(u)-ARRAY['input_cost','total_cost','actual_cost'])::text))::text"
        )
        sql.append(
            f"SELECT 'EU\t' || u.id::text || '\t' || u.api_key_id::text || '\t' || "
            f"md5(COALESCE(u.request_id,'')) || '\t' || {usage_json} "
            "FROM usage_logs u WHERE EXISTS(SELECT 1 FROM experiment_quota_charges c "
            "WHERE c.request_id=u.request_id AND c.api_key_id=u.api_key_id) ORDER BY u.id;"
        )

    sql.append('COMMIT;')
    return '\n'.join(sql)


def consume_streaming_snapshot(lines, stamp, watermark=None):
    """Aggregate streamed psql lines into a compact, JSON-serializable snapshot dict."""
    from api_fallback_upgrade import TABLES as FALLBACK_TABLES

    wm = watermark
    result = {
        'snapshot_mode': SNAPSHOT_MODE,
        'as_of': stamp,
        'watermark_ref': wm,
        'immutable': {key: [] for key in SMALL_IMMUTABLE_KEYS},
        'immutable_digests': {
            'personal_reset_requests': {'count': 0, 'sha256': EMPTY_SHA256},
        },
        'clocks': [],
        'migrations': [],
        'access': None,
        'ultrafast_enabled': False,
        'account_standby': [],
        'channel_ultrafast': [],
        'fallback': {table: [] for table in (*FALLBACK_TABLES, 'api_fallback_requests')},
        'durable_async_jobs': [],
        'durable_digests': {},
        'reservations_digest': {},
        'requests_digest': {},
        'experiment': {
            'policy': [],
            'settlement_events_digest': {},
            'added_settlement_events': [],
            'attempts_digest': {},
            'charges_digest': {},
            'mutable_charges': [],
            'tracked_charges': [],
            'usage_digest': {},
            'mutable_usage': [],
            'tracked_usage': [],
        },
    }

    prr_hash = hashlib.sha256()
    prr_count = 0

    durable_hashers = {table: hashlib.sha256() for table in DURABLE_ID_TABLES}
    durable_counts = {table: 0 for table in DURABLE_ID_TABLES}
    durable_max = {table: None for table in DURABLE_ID_TABLES}
    res_hash = hashlib.sha256()
    res_count = 0
    res_max_started_at = wm['reservations_max_started_at'] if wm is not None else None
    totals = {}

    req_all_hash = hashlib.sha256()
    req_all_count = 0
    req_max_id = None
    req_settled_hash = hashlib.sha256()
    req_settled_count = 0
    req_mutable_ids = []
    req_wm_mutable_set = set(_int_list(wm['requests_mutable_ids'])) if wm is not None else set()

    ev_hash = hashlib.sha256()
    ev_count = 0
    ev_max_id = None

    att_hash = hashlib.sha256()
    att_count = 0
    att_max_id = None

    ch_settled_hash = hashlib.sha256()
    ch_settled_count = 0
    ch_max_id = None
    ch_mutable_ids = []
    ch_mutable_keys = set()
    ch_wm_mutable_set = set(_int_list(wm['charges_mutable_ids'])) if wm is not None else set()

    usage_settled_hash = hashlib.sha256()
    usage_settled_count = 0
    usage_max_id = None
    usage_wm_max_id = _int_or_none(wm['usage_max_id']) if wm is not None else None
    wm_mutable_keys = (
        {(str(pair[0]), int(pair[1])) for pair in wm['charges_mutable_keys']}
        if wm is not None else set()
    )
    wm_mutable_fp = {
        (key_id, hashlib.md5(req_id.encode('utf-8')).hexdigest())
        for req_id, key_id in wm_mutable_keys
    }
    before_mutable_fp = set()

    for raw_line in lines:
        line = raw_line.rstrip('\r\n')
        if not line:
            continue
        parts = line.split('\t', 1)
        if len(parts) != 2:
            raise DeliveryError('Invalid streaming snapshot line; partial rows rejected')
        tag, rest = parts

        if tag == 'J':
            section, payload = rest.split('\t', 1)
            row = json.loads(payload)
            if section.startswith('immutable.'):
                result['immutable'][section.split('.', 1)[1]].append(row)
            elif section.startswith('fallback.'):
                result['fallback'][section.split('.', 1)[1]].append(row)
            elif section == 'clocks':
                result['clocks'].append(row)
            elif section == 'migrations':
                result['migrations'].append(row)
            elif section == 'access':
                result['access'] = row
                result['ultrafast_enabled'] = result['access'].pop('ultrafast_enabled')
            elif section == 'account_standby':
                result['account_standby'] = row
            elif section == 'channel_ultrafast':
                result['channel_ultrafast'] = row
            elif section == 'experiment.policy':
                result['experiment']['policy'].append(row)
            elif section == 'durable_async_jobs':
                result['durable_async_jobs'].append(row)
            else:
                raise DeliveryError(f'Unknown snapshot section: {section}')

        elif tag == 'H':
            section, payload = rest.split('\t', 1)
            if section != 'personal_reset_requests':
                raise DeliveryError(f'Unknown hashed section: {section}')
            _feed(prr_hash, payload)
            prr_count += 1

        elif tag == 'D':
            table, id_text = rest.split('\t', 1)
            row_id = int(id_text)
            _feed(durable_hashers[table], id_text)
            durable_counts[table] += 1
            durable_max[table] = row_id

        elif tag == 'RM':
            res_max_started_at = _instant(rest).isoformat() if rest else None

        elif tag == 'R':
            _feed(res_hash, rest)
            res_count += 1

        elif tag == 'C':
            key, count_text = rest.split('\t', 1)
            totals[key] = int(count_text)

        elif tag == 'Q':
            id_text, state, payload = rest.split('\t', 2)
            row_id = int(id_text)
            _feed(req_all_hash, id_text)
            req_all_count += 1
            req_max_id = row_id
            if wm is None:
                if state in ('settled', 'imported'):
                    _feed(req_settled_hash, payload)
                    req_settled_count += 1
                else:
                    req_mutable_ids.append(row_id)
            else:
                if row_id not in req_wm_mutable_set:
                    _feed(req_settled_hash, payload)
                    req_settled_count += 1

        elif tag == 'EE':
            id_text, payload = rest.split('\t', 1)
            row_id = int(id_text)
            _feed(ev_hash, payload)
            ev_count += 1
            ev_max_id = row_id

        elif tag == 'EA':
            result['experiment']['added_settlement_events'].append(json.loads(rest))

        elif tag == 'ET':
            id_text, payload = rest.split('\t', 1)
            row_id = int(id_text)
            _feed(att_hash, payload)
            att_count += 1
            att_max_id = row_id

        elif tag == 'EC':
            id_text, state, payload = rest.split('\t', 2)
            row_id = int(id_text)
            ch_max_id = row_id
            if state == 'settled':
                _feed(ch_settled_hash, payload)
                ch_settled_count += 1
            else:
                row = json.loads(payload)
                result['experiment']['mutable_charges'].append(row)
                ch_mutable_ids.append(row_id)
                key = (str(row['request_id']), int(row['api_key_id']))
                ch_mutable_keys.add(key)
                before_mutable_fp.add((key[1], hashlib.md5(key[0].encode('utf-8')).hexdigest()))

        elif tag == 'ECP':
            id_text, payload = rest.split('\t', 1)
            row_id = int(id_text)
            if row_id not in ch_wm_mutable_set:
                _feed(ch_settled_hash, payload)
                ch_settled_count += 1

        elif tag == 'ECT':
            result['experiment']['tracked_charges'].append(json.loads(rest))

        elif tag == 'EU':
            id_text, key_id_text, req_md5, payload = rest.split('\t', 3)
            row_id = int(id_text)
            key_id = int(key_id_text)
            usage_max_id = row_id
            if wm is None:
                is_mutable = False
                if (key_id, req_md5) in before_mutable_fp:
                    parsed = json.loads(payload)
                    if (str(parsed['request_id']), int(parsed['api_key_id'])) in ch_mutable_keys:
                        result['experiment']['mutable_usage'].append(parsed)
                        is_mutable = True
                if not is_mutable:
                    _feed(usage_settled_hash, payload)
                    usage_settled_count += 1
            else:
                is_tracked = False
                if (key_id, req_md5) in wm_mutable_fp:
                    parsed = json.loads(payload)
                    if (str(parsed['request_id']), int(parsed['api_key_id'])) in wm_mutable_keys:
                        result['experiment']['tracked_usage'].append(parsed)
                        is_tracked = True
                if not is_tracked and usage_wm_max_id is not None and row_id <= usage_wm_max_id:
                    _feed(usage_settled_hash, payload)
                    usage_settled_count += 1

        else:
            raise DeliveryError(f'Unknown streaming snapshot tag: {tag}')

    result['immutable_digests']['personal_reset_requests'] = {
        'count': prr_count,
        'sha256': prr_hash.hexdigest(),
    }
    for table in DURABLE_ID_TABLES:
        result['durable_digests'][table] = {
            'count': durable_counts[table],
            'max_id': durable_max[table],
            'sha256': durable_hashers[table].hexdigest(),
            'total_count': totals.get('durable.' + table, durable_counts[table]),
        }
    result['reservations_digest'] = {
        'count': res_count,
        'max_started_at': res_max_started_at,
        'sha256': res_hash.hexdigest(),
        'total_count': totals.get('durable.coding_quota_reservations', res_count),
    }
    result['requests_digest'] = {
        'all_ids_count': req_all_count,
        'all_ids_sha256': req_all_hash.hexdigest(),
        'max_id': req_max_id,
        'settled_count': req_settled_count,
        'settled_sha256': req_settled_hash.hexdigest(),
        'mutable_ids': req_mutable_ids if wm is None else wm['requests_mutable_ids'],
        'total_count': totals.get('requests', req_all_count),
    }
    result['experiment']['settlement_events_digest'] = {
        'count': ev_count,
        'max_id': ev_max_id,
        'sha256': ev_hash.hexdigest(),
    }
    result['experiment']['attempts_digest'] = {
        'count': att_count,
        'max_id': att_max_id,
        'sha256': att_hash.hexdigest(),
        'total_count': totals.get('experiment.attempts', att_count),
    }
    result['experiment']['charges_digest'] = {
        'settled_count': ch_settled_count,
        'settled_sha256': ch_settled_hash.hexdigest(),
        'max_id': ch_max_id,
        'mutable_ids': ch_mutable_ids if wm is None else wm['charges_mutable_ids'],
        'mutable_keys': (
            sorted([req_id, key_id] for req_id, key_id in ch_mutable_keys)
            if wm is None else wm['charges_mutable_keys']
        ),
    }
    result['experiment']['usage_digest'] = {
        'settled_count': usage_settled_count,
        'settled_sha256': usage_settled_hash.hexdigest(),
        'max_id': usage_max_id,
    }
    return result


def assert_streaming_preserved(before, after, allowed_migrations):
    """Verify full quota, migration, access, and experiment preservation on streaming snapshots."""
    if before.get('snapshot_mode') != SNAPSHOT_MODE or after.get('snapshot_mode') != SNAPSHOT_MODE:
        raise DeliveryError('Streaming preservation check requires streaming-digest-v1 before/after snapshots')
    if after.get('watermark_ref') != extract_watermark(before):
        raise DeliveryError('After snapshot watermark does not match before snapshot')

    # 1. Fixed reference time and clocks.
    for key in ('as_of', 'clocks'):
        if before[key] != after[key]:
            raise DeliveryError(key + ' changed at the fixed reference time')

    # 2. Migrations: prior migrations unchanged, added migrations match exact allowlist.
    prior_names = {row['filename'] for row in before['migrations']}
    added_migrations = [row for row in after['migrations'] if row['filename'] not in prior_names]
    if {row['filename']: row['checksum'] for row in added_migrations} != dict(allowed_migrations or {}):
        raise DeliveryError('Unexpected accounting migration addition or database checksum')
    if [row for row in after['migrations'] if row['filename'] in prior_names] != before['migrations']:
        raise DeliveryError('migrations changed at the fixed reference time')

    # 3. Durable ID tables (prefix SHA-256 + monotonic total_count), reservations, and async jobs.
    for table in DURABLE_ID_TABLES:
        b_dig = before['durable_digests'][table]
        a_dig = after['durable_digests'][table]
        if (a_dig['count'] != b_dig['count']
                or a_dig['sha256'] != b_dig['sha256']
                or a_dig['total_count'] < b_dig['count']):
            raise DeliveryError('Persistent tasks disappeared: ' + table)
    b_res = before['reservations_digest']
    a_res = after['reservations_digest']
    if (a_res['count'] != b_res['count']
            or a_res['sha256'] != b_res['sha256']
            or a_res['total_count'] < b_res['count']):
        raise DeliveryError('Persistent tasks disappeared: coding_quota_reservations')
    if not set(before['durable_async_jobs']).issubset(after['durable_async_jobs']):
        raise DeliveryError('Persistent tasks disappeared: coding_quota_async_jobs')

    # 4. coding_quota_requests: every prior ID present and every prior settled/imported row bit-identical.
    b_req = before['requests_digest']
    a_req = after['requests_digest']
    if a_req['all_ids_count'] != b_req['all_ids_count'] or a_req['all_ids_sha256'] != b_req['all_ids_sha256']:
        raise DeliveryError('Original request disappeared')
    if a_req['settled_count'] != b_req['settled_count'] or a_req['settled_sha256'] != b_req['settled_sha256']:
        raise DeliveryError('Original settled/imported charge changed')

    # 5. Experiment accounting preservation and immutable-evidence settlement explanation.
    b_exp, a_exp = before['experiment'], after['experiment']
    if b_exp.get('policy') != a_exp.get('policy'):
        raise DeliveryError('Experiment allowance policy changed during replacement')
    if (a_exp['settlement_events_digest']['count'] != b_exp['settlement_events_digest']['count']
            or a_exp['settlement_events_digest']['sha256'] != b_exp['settlement_events_digest']['sha256']):
        raise DeliveryError('Original experiment settlement evidence changed or disappeared')
    if (a_exp['attempts_digest']['count'] != b_exp['attempts_digest']['count']
            or a_exp['attempts_digest']['sha256'] != b_exp['attempts_digest']['sha256']):
        raise DeliveryError('A durable experiment attempt disappeared or changed identity')
    if (a_exp['charges_digest']['settled_count'] != b_exp['charges_digest']['settled_count']
            or a_exp['charges_digest']['settled_sha256'] != b_exp['charges_digest']['settled_sha256']):
        raise DeliveryError('Original settled experiment charge disappeared or changed')
    if (a_exp['usage_digest']['settled_count'] != b_exp['usage_digest']['settled_count']
            or a_exp['usage_digest']['settled_sha256'] != b_exp['usage_digest']['settled_sha256']):
        raise DeliveryError('Original settled usage metadata, tokens, timestamps, or cost changed')

    added = a_exp['added_settlement_events']
    _indexed(added, 'id')
    additions = _indexed(added, 'charge_id')
    old_mutable = _indexed(b_exp['mutable_charges'])
    tracked_charges = _indexed(a_exp['tracked_charges'])
    before_charge_max = b_exp['charges_digest']['max_id']
    before_mutable_ids = set(b_exp['charges_digest']['mutable_ids'])
    reference = _instant(before['as_of'])

    for event in added:
        cid = event['charge_id']
        if before_charge_max is not None and cid <= before_charge_max and cid not in before_mutable_ids:
            raise DeliveryError('Settlement cannot rewrite an original settled charge')
        charge = tracked_charges.get(cid)
        if charge is None or charge['state'] != 'settled' or _amount(charge['amount']) != _amount(event['amount']):
            raise DeliveryError('Settlement evidence does not match the final experiment charge')
        if _instant(event['created_at']) < reference or not re.fullmatch(r'[0-9a-f]{64}', event.get('evidence_sha256', '')):
            raise DeliveryError('New settlement lacks current immutable source evidence')
        if not event.get('evidence_source') or 'original_usage_costs' not in event:
            raise DeliveryError('Settlement must preserve its source and original usage costs')
        for field in ('request_id', 'api_key_id', 'user_id', 'account_id', 'upstream_request_id'):
            if event[field] != charge[field]:
                raise DeliveryError('Settlement charge identity changed: ' + field)
        if not _same_time(event['started_at'], charge['started_at']):
            raise DeliveryError('Settlement moved the original request time')
        prior = old_mutable.get(cid)
        if prior is not None and (prior['state'] not in ('pending', 'unresolved')
                                  or event['previous_state'] != prior['state']
                                  or event.get('previous_amount') != prior.get('amount')):
            raise DeliveryError('Settlement cannot rewrite an original settled charge')

    for cid, row in old_mutable.items():
        following = tracked_charges.get(cid)
        if following is None:
            raise DeliveryError('Original experiment charge disappeared')
        immutable = set(row) - CHARGE_RETRY_FIELDS - {'state', 'amount'}
        if any(row[field] != following.get(field) for field in immutable):
            raise DeliveryError('Original experiment request or billing identity changed')
        if (row['state'], row.get('amount')) != (following['state'], following.get('amount')) and cid not in additions:
            raise DeliveryError('Experiment charge changed without a new settlement event')

    for cid, charge in tracked_charges.items():
        if cid not in old_mutable and charge['state'] == 'settled' and cid not in additions:
            raise DeliveryError('New settled experiment charge has no immutable settlement evidence')

    old_usage = _indexed(b_exp['mutable_usage'])
    tracked_usage = _indexed(a_exp['tracked_usage'])
    by_request = {(row['request_id'], row['api_key_id']): row for row in added}
    for uid, row in old_usage.items():
        following = tracked_usage.get(uid)
        if following is None or any(row[field] != following.get(field) for field in
                                     ('request_id', 'api_key_id', 'immutable_hash')):
            raise DeliveryError('Original usage metadata, tokens or timestamps changed')
        event = by_request.get((row['request_id'], row['api_key_id']))
        changed_price = any(row[field] != following.get(field) for field in USAGE_COST_FIELDS)
        if event is not None or changed_price:
            if event is None or any(_amount(row[field]) != 0 or _amount(following[field]) != _amount(event['amount'])
                                    for field in USAGE_COST_FIELDS):
                raise DeliveryError('Usage price changed without the same zero-to-known settlement')

    # 6. Reconcile experiment wallet anchor deltas using exact settlement evidence, then check all immutable tables.
    adjusted_anchors = copy.deepcopy(after['immutable']['anchors'])
    old_anchors = {(row['id'], row['purpose']): row for row in before['immutable']['anchors']}
    for following in adjusted_anchors:
        prior = old_anchors.get((following['id'], following['purpose']))
        if following['purpose'] != 'experiment' or prior is None:
            continue
        user_events = [row for row in added if row['user_id'] == following['id']]
        active_start = _wallet_start(prior, reference)
        delta = sum((_amount(row['amount']) for row in user_events if _instant(row['started_at']) >= active_start), Decimal(0))
        expected_start = active_start if delta else _instant(prior['window_start'])
        expected_used = (_amount(prior['used_amount']) if active_start == _instant(prior['window_start']) else Decimal(0)) + delta
        if not delta:
            expected_used = _amount(prior['used_amount'])
        precision = Decimal('0.00000001')
        if (_amount(following['used_amount']).quantize(precision) != expected_used.quantize(precision)
                or _instant(following['window_start']) != expected_start):
            raise DeliveryError('Experiment wallet delta is not exactly explained by same-user, original-period settlement evidence')
        following['used_amount'], following['window_start'] = prior['used_amount'], prior['window_start']

    after_immutable = dict(after['immutable'])
    after_immutable['anchors'] = adjusted_anchors
    for name, rows in before['immutable'].items():
        if not {json_hash(row) for row in rows}.issubset({json_hash(row) for row in after_immutable.get(name, [])}):
            raise DeliveryError('Persistent audit/wallet data changed: ' + name)
    if before['immutable_digests'] != after['immutable_digests']:
        raise DeliveryError('Persistent audit/wallet data changed: personal_reset_requests')

    # 7. Access, Ultra Fast, standby, and channel pricing preservation.
    if before['access'] != after['access'] or after['ultrafast_enabled']:
        raise DeliveryError('Existing access or Ultra Fast configuration changed')
    if before['fallback'] != after['fallback']:
        raise DeliveryError('Accounting repair must preserve disabled standby and all prior paid evidence')
    if before['account_standby'] != after['account_standby']:
        raise DeliveryError('Standby account configuration changed during deployment')
    if before['channel_ultrafast'] != after['channel_ultrafast']:
        raise DeliveryError('Channel Ultra Fast pricing changed during deployment')


class StreamingCIUpgradeRuntime(UpstreamV0225Runtime):
    """Docker runtime using constant-memory streaming SHA-256 MVCC snapshots."""

    def __init__(self, root, release, app='sub2api', database='sub2api-postgres'):
        super().__init__(root, release, app=app, database=database)
        self._before_watermark = None

    def snapshot(self, as_of):
        stamp = _instant(as_of).isoformat()
        tables = self._tables()
        wm = self._before_watermark
        sql = build_streaming_sql(stamp, tables, watermark=wm)
        snap = consume_streaming_snapshot(stream_rows(self._command(), sql), stamp, watermark=wm)
        if self._before_watermark is None:
            self._before_watermark = extract_watermark(snap)
        return snap
