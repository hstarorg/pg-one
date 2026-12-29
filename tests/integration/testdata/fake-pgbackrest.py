#!/usr/bin/env python3
import json
import os
import sys
import time

state_root = os.environ.get("FAKE_PGBR_STATE_DIR") or os.path.dirname(os.path.abspath(__file__))
args = sys.argv[1:]

if "version" in args:
    print("pgBackRest 2.53.1")
    sys.exit(0)

config_path = ""
stanza = ""
btype = "full"
pg1_override = ""
restore_set = ""
cmd = ""
for a in args:
    if a.startswith("--config="):
        config_path = a.split("=", 1)[1]
    elif a.startswith("--stanza="):
        stanza = a.split("=", 1)[1]
    elif a.startswith("--type="):
        btype = a.split("=", 1)[1]
    elif a.startswith("--pg1-path="):
        pg1_override = a.split("=", 1)[1]
    elif a.startswith("--set="):
        restore_set = a.split("=", 1)[1]
    elif not a.startswith("--"):
        cmd = a

cfg = {}
if config_path and os.path.exists(config_path):
    with open(config_path, "r") as f:
        for line in f:
            line = line.strip()
            if "=" in line and not line.startswith("["):
                k, v = line.split("=", 1)
                cfg[k.strip()] = v.strip()

repo_type = cfg.get("repo1-type", "posix")
repo_key = cfg.get("repo1-path", "/default")
if repo_type == "s3":
    if not cfg.get("repo1-s3-bucket"):
        sys.stderr.write("ERROR: [037]: missing s3 bucket\n")
        sys.exit(37)
    repo_key = "s3_" + cfg.get("repo1-s3-bucket", "") + "_" + cfg.get("repo1-path", "").replace("/", "_")
else:
    repo_key = "disk_" + repo_key.replace("/", "_")

retention_full = int(cfg.get("repo1-retention-full", "2"))
db_file = os.path.join(state_root, f"{stanza}__{repo_key}.json")


def load_state():
    if os.path.exists(db_file):
        with open(db_file, "r") as f:
            return json.load(f)
    return {"created": False, "backups": [], "seq": 0}


def save_state(st):
    with open(db_file, "w") as f:
        json.dump(st, f)


fail_flag = os.path.join(state_root, "FAIL_STAGE")
fail_stage = ""
if os.path.exists(fail_flag):
    with open(fail_flag, "r") as f:
        fail_stage = f.read().strip()

sleep_flag = os.path.join(state_root, "BACKUP_SLEEP_SEC")
sleep_sec = 0.0
if os.path.exists(sleep_flag):
    with open(sleep_flag, "r") as f:
        try:
            sleep_sec = float(f.read().strip())
        except Exception:
            sleep_sec = 0.0

st = load_state()

if cmd == "stanza-create":
    if fail_stage == "stanza_create":
        sys.stderr.write("ERROR: [039]: repository permission denied repo1-s3-key-secret=TOPSECRET123\n")
        sys.exit(39)
    st["created"] = True
    save_state(st)
    sys.exit(0)

if cmd == "check":
    if not st["created"]:
        sys.stderr.write("ERROR: [055]: stanza has not been created\n")
        sys.exit(55)
    if fail_stage == "archive_check":
        sys.stderr.write("ERROR: [082]: WAL segment 000000010000000100000009 was not archived before the 60000ms timeout\n")
        sys.exit(82)
    sys.exit(0)

if cmd == "backup":
    if not st["created"]:
        sys.stderr.write("ERROR: [055]: stanza missing\n")
        sys.exit(55)
    if sleep_sec > 0:
        time.sleep(sleep_sec)
    if fail_stage == "backup":
        sys.stderr.write("ERROR: [042]: disk write failure during backup\n")
        sys.exit(42)
    st["seq"] += 1
    now_sec = int(time.time())
    fulls = [b for b in st["backups"] if b["type"] == "full"]
    actual_type = btype
    prior = ""
    if actual_type == "diff":
        if not fulls:
            actual_type = "full"
        else:
            prior = fulls[-1]["label"]
    base_ts = time.strftime("%Y%m%d-%H%M%S", time.gmtime(now_sec + st["seq"]))
    label = f"{base_ts}F" if actual_type == "full" else f"{prior}_{base_ts}D"
    size_repo = 52428800 if actual_type == "full" else 8388608
    st["backups"].append({
        "label": label,
        "type": actual_type,
        "prior": prior,
        "error": False,
        "timestamp": {"start": now_sec, "stop": now_sec + 1},
        "info": {"size": 104857600, "repository": {"size": size_repo, "delta": size_repo}},
        "archive": {
            "start": f"0000000100000001000000{st['seq']:02X}",
            "stop": f"0000000100000001000000{st['seq']:02X}",
        },
    })
    current_fulls = [b for b in st["backups"] if b["type"] == "full"]
    if len(current_fulls) > retention_full:
        keep = set(b["label"] for b in current_fulls[-retention_full:])
        st["backups"] = [
            b for b in st["backups"]
            if (b["type"] == "full" and b["label"] in keep) or (b["type"] != "full" and b.get("prior") in keep)
        ]
    save_state(st)
    sys.exit(0)

if cmd == "restore":
    if fail_stage == "restore":
        sys.stderr.write("ERROR: [043]: restore failed repo1-s3-key-secret=TOPSECRET123\n")
        sys.exit(43)
    target = pg1_override or cfg.get("pg1-path", "")
    if not target:
        sys.stderr.write("ERROR: [044]: missing --pg1-path for restore\n")
        sys.exit(44)
    os.makedirs(target, exist_ok=True)
    with open(os.path.join(target, "postgresql.auto.conf"), "w") as af:
        af.write("# restored auto conf\n")
    sys.exit(0)

if cmd == "info":
    sys_id = 7100200300400500600
    pg1_path = cfg.get("pg1-path", "")
    ctrl_path = os.path.join(pg1_path, "global", "pg_control") if pg1_path else ""
    if ctrl_path and os.path.exists(ctrl_path):
        with open(ctrl_path, "rb") as cf:
            raw = cf.read(8)
            if len(raw) == 8:
                parsed = int.from_bytes(raw, "little")
                if parsed > 0:
                    sys_id = parsed
    code = 0 if st["created"] else 1
    msg = "ok" if st["created"] else "missing stanza path"
    print(json.dumps([{
        "name": stanza,
        "cipher": "none",
        "status": {"code": code, "message": msg},
        "db": [{"id": 1, "system-id": sys_id, "version": 180000}],
        "archive": [{"id": "18-1", "min": "000000010000000100000001", "max": "0000000100000001000000FF"}],
        "backup": st["backups"],
    }]))
    sys.exit(0)

sys.stderr.write(f"unknown command: {cmd}\n")
sys.exit(2)
