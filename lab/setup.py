"""Prepares the lab's New API: the root user, prices, channels, two members, API keys, the gate plugin
bound to the channels that will be in categories, and an access token for the quota service.

    python3 setup.py RUN_DIR

Writes RUN_DIR/lab.json and RUN_DIR/newapi_token. The passwords below exist only in the lab.
"""
import hashlib, json, os, pathlib, secrets, subprocess, sys, time, urllib.error, urllib.request

BASE = "http://127.0.0.1:13000"
MOCK, MOCK_FAIL = "http://127.0.0.1:18081", "http://127.0.0.1:18083"
GATE, GATE_SECRET = "http://127.0.0.1:18091", "lab-gate-secret-0123456789abcdef"
DSN = "postgresql://newapi_lab:newapi_lab@127.0.0.1:%s/newapi_lab" % os.environ.get("PGPORT", "5432")
ROOT_PW, MEMBER_PW = "Lab-root-pw-1", "Lab-member-pw-1"
HERE = pathlib.Path(__file__).parent

# name, model, upstream, priority. Every model costs the same: 150000 quota units ($0.30) a request.
CHANNELS = [
    ("ch-gpt", "gpt-lab", MOCK, 0),
    ("ch-gemini", "gemini-lab", MOCK, 0),
    ("ch-deepseek", "deepseek-lab", MOCK, 0),
    ("ch-free", "free-lab", MOCK, 0),            # stays outside every category
    ("ch-retry-a", "retry-lab", MOCK_FAIL, 10),  # tried first, always fails
    ("ch-retry-b", "retry-lab", MOCK, 0),
    ("ch-later", "later-lab", MOCK, 0),          # put in a category later, without the gate: checks.py binds it
    ("ch-page", "page-lab", MOCK, 0),            # the same, for the page: its button binds it
]
GATED = ["ch-gpt", "ch-gemini", "ch-deepseek", "ch-retry-a", "ch-retry-b"]


def call(method, path, body=None, bearer=None):
    req = urllib.request.Request(BASE + path, data=None if body is None else json.dumps(body).encode(), method=method)
    req.add_header("Content-Type", "application/json")
    if bearer:
        req.add_header("Authorization", "Bearer " + bearer)
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            raw = r.read()
    except urllib.error.HTTPError as e:
        raw = e.read()
    try:
        return json.loads(raw)
    except ValueError:
        return {"raw": raw.decode(errors="replace")[:500]}


def must(r, what):
    if not r.get("success"):
        sys.exit("FAILED %s: %s" % (what, json.dumps(r, ensure_ascii=False)[:800]))
    return r.get("data")


def login(username, password):
    data = must(call("POST", "/api/user/login", {"username": username, "password": password}), "login " + username)
    return data["access_token"], data["user"]["id"]


def main():
    run = pathlib.Path(sys.argv[1])
    lab = {}
    if not call("GET", "/api/setup")["data"]["status"]:
        must(call("POST", "/api/setup", {"username": "root", "password": ROOT_PW, "confirmPassword": ROOT_PW,
                                         "SelfUseModeEnabled": False, "DemoSiteEnabled": False}), "setup")
    root, lab["root_id"] = login("root", ROOT_PW)

    ratios = json.dumps({model: 1 for _, model, _, _ in CHANNELS})
    must(call("PUT", "/api/option/", {"key": "ModelRatio", "value": ratios}, root), "ModelRatio")
    must(call("PUT", "/api/option/", {"key": "CompletionRatio", "value": ratios}, root), "CompletionRatio")

    for name, model, upstream, priority in CHANNELS:
        must(call("POST", "/api/channel/", {"mode": "single", "channel": {
            "type": 1, "name": name, "key": "sk-mock-" + name, "base_url": upstream, "models": model,
            "group": "default", "status": 1, "priority": priority, "weight": 0}}, root), "channel " + name)
    rows = must(call("GET", "/api/channel/?p=1&page_size=50", bearer=root), "list channels")["items"]
    lab["channels"] = {row["name"]: row["id"] for row in rows}

    for name in ("u1", "u2"):
        must(call("POST", "/api/user/", {"username": name, "password": MEMBER_PW, "display_name": name.upper()}, root), "user " + name)
    # Two more in a user group of their own, for the page's "add a whole group" step. They never send a request.
    for name in ("u3", "u4"):
        must(call("POST", "/api/user/", {"username": name, "password": MEMBER_PW, "display_name": name.upper()}, root), "user " + name)
    rows = must(call("GET", "/api/user/?p=1&page_size=50", bearer=root), "list users")["items"]
    lab["users"] = {row["username"]: row["id"] for row in rows if row["username"] != "root"}
    for row in rows:
        if row["username"] in ("u3", "u4"):
            must(call("PUT", "/api/user/", {"id": row["id"], "username": row["username"], "display_name": row["display_name"],
                                            "group": "team-b"}, root), "group of " + row["username"])
    # Members start with an empty wallet: everything in it will come from their shares.
    for uid in lab["users"].values():
        must(call("POST", "/api/user/manage", {"id": uid, "action": "add_quota", "mode": "override", "value": 0}, root), "empty wallet")

    lab["keys"] = {}
    for name, password in (("root", ROOT_PW), ("u1", MEMBER_PW), ("u2", MEMBER_PW)):
        bearer, _ = login(name, password)
        must(call("POST", "/api/token/", {"name": name + "-key", "remain_quota": 0, "unlimited_quota": True,
                                          "expired_time": -1, "group": ""}, bearer), "token " + name)
        token = must(call("GET", "/api/token/?p=1&size=10", bearer=bearer), "tokens")["items"][0]
        key = must(call("POST", "/api/token/%d/key" % token["id"], bearer=bearer), "key")
        lab["keys"][name] = "sk-" + (key["key"] if isinstance(key, dict) else key)

    # The gate: one instance, bound to the channels that will be in categories (not global).
    source = (HERE.parent / "plugin" / "quota_gate.js").read_text(encoding="utf-8")
    must(call("POST", "/api/plugin/task", {"source": source, "remark": "lab"}, root), "upload plugin")
    must(call("PUT", "/api/request_plugin/instances", {"instances": [{
        "id": "quota-gate-1", "name": "额度闸门", "plugin": "quota-gate", "enabled": True, "global": False,
        "groups": [], "models": [], "config": {"url": GATE, "secret": GATE_SECRET, "exempt": [], "failOpen": False}}]}, root), "instance")
    for name in GATED:
        cid = lab["channels"][name]
        setting = json.loads(must(call("GET", "/api/channel/%d" % cid, bearer=root), "channel")["setting"] or "{}")
        setting["request_plugins"] = ["quota-gate-1"]
        must(call("PUT", "/api/channel/", {"id": cid, "setting": json.dumps(setting)}, root), "bind " + name)
    # A setting of its own, which binding the gate must keep.
    must(call("PUT", "/api/channel/", {"id": lab["channels"]["ch-later"], "setting": json.dumps({"thinking_to_content": True})}, root),
         "setting of ch-later")

    # An access token for the service. In a deployment the administrator creates it in the dashboard
    # (personal settings → access tokens), which asks for a security verification; the lab writes the
    # row itself, the way New API stores it: only the SHA-256 of the token.
    token = "nap_" + secrets.token_hex(22)[:43]
    sql = ("INSERT INTO user_access_tokens (user_id, name, token_hash, token_hint, scopes, expires_at, created_at) "
           "VALUES (%d, 'quota-lab', '%s', '%s', '[\"profile:read\",\"user:write\"]', 0, %d)"
           % (lab["root_id"], hashlib.sha256(token.encode()).hexdigest(), token[-4:], int(time.time())))
    subprocess.run(["psql", "-q", "-v", "ON_ERROR_STOP=1", DSN, "-c", sql], check=True)
    path = run / "newapi_token"
    path.write_text(token)
    path.chmod(0o600)

    (run / "lab.json").write_text(json.dumps(lab, ensure_ascii=False, indent=1), encoding="utf-8")
    print(json.dumps({k: v for k, v in lab.items() if k != "keys"}, ensure_ascii=False))


if __name__ == "__main__":
    main()
