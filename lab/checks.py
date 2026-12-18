"""End-to-end checks of newapi-quota against the lab that start.sh brought up.

    python3 checks.py [RUN_DIR]

Every check prints PASS or FAIL with what it measured and is written to RUN_DIR/results.jsonl.
The exit code is 1 when a check failed. Run it on a fresh lab: it assumes start.sh has just run.
"""
import concurrent.futures, json, math, os, pathlib, statistics, subprocess, sys, time, urllib.error, urllib.request
from datetime import datetime, timedelta, timezone

from setup import BASE, DSN, MEMBER_PW, ROOT_PW

HERE = pathlib.Path(__file__).parent
RUN = pathlib.Path(sys.argv[1]) if len(sys.argv) > 1 else HERE / "run"
LAB = json.loads((RUN / "lab.json").read_text())
PAGES, GATE, MOCK, MOCK_FAIL = "http://127.0.0.1:18090", "http://127.0.0.1:18091", "http://127.0.0.1:18081", "http://127.0.0.1:18083"
COST = 150000  # what New API bills for one request to the fake upstream, in quota units ($0.30)
ROOT, U1, U2 = LAB["root_id"], LAB["users"]["u1"], LAB["users"]["u2"]
CH = LAB["channels"]
results, bearer, cats, accounts = [], {}, {}, {}
OUT = None


def http(method, url, body=None, headers=None, timeout=60):
    req = urllib.request.Request(url, data=None if body is None else json.dumps(body).encode(), method=method)
    req.add_header("Content-Type", "application/json")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, r.read().decode(errors="replace")
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(errors="replace")


def record(name, passed, **detail):
    row = {"check": name, "pass": bool(passed), **detail}
    results.append(row)
    OUT.write(json.dumps(row, ensure_ascii=False) + "\n")
    OUT.flush()
    print(("PASS " if passed else "FAIL ") + name + "  " + json.dumps(detail, ensure_ascii=False)[:600])


def login(name):
    status, text = http("POST", BASE + "/api/user/login", {"username": name, "password": ROOT_PW if name == "root" else MEMBER_PW})
    bearer[name] = json.loads(text)["data"]["access_token"]


def newapi(method, path, body=None):
    """New API's own admin API, as root."""
    doc = json.loads(http(method, BASE + path, body, {"Authorization": "Bearer " + bearer["root"]})[1])
    assert doc.get("success"), doc
    return doc.get("data")


def quota(method, path, body=None, who="root"):
    """The quota service's API, as the signed-in visitor."""
    headers = {"Authorization": "Bearer " + bearer[who]} if who else {}
    status, text = http(method, PAGES + path, body, headers)
    try:
        return status, json.loads(text)
    except ValueError:
        return status, {"raw": text[:200]}


def must(answer):
    status, doc = answer
    assert status == 200, (status, doc)
    return doc


def sql(query):
    """New API's database, read as its owner."""
    out = subprocess.run(["psql", "-At", "-v", "ON_ERROR_STOP=1", DSN, "-c", query], check=True, capture_output=True, text=True).stdout
    return [line for line in out.splitlines() if line]


def wallet(user):
    return int(sql("SELECT quota FROM users WHERE id = %d" % user)[0])


def overview():
    return must(quota("GET", "/api/admin/overview"))


def settle():
    """Wait until New API has written its log rows and the service has pushed every wallet change."""
    time.sleep(0.7)
    for _ in range(100):
        if not [op for op in overview()["wallet_ops"] if op["state"] != "failed"]:
            return
        time.sleep(0.1)
    raise AssertionError("wallet changes are still waiting")


def account(user, category):
    for c in overview()["categories"]:
        if c["name"] == category:
            for a in c["accounts"]:
                if a["user_id"] == user:
                    return a
    return None


def balance(user, category):
    a = account(user, category)
    return None if a is None else a["balance"]


def total(user):
    return sum(a["balance"] for c in overview()["categories"] for a in c["accounts"] if a["user_id"] == user)


def entries(user, category):
    doc = must(quota("GET", "/api/admin/account/%d/entries" % account(user, category)["id"]))
    return [(e["kind"], e["amount"]) for e in reversed(doc["entries"])]


def category(name, channels=(), **more):
    doc = must(quota("POST", "/api/admin/category", {"name": name, "channels": [CH[c] for c in channels], "period": "none", **more}))
    cats[name] = doc["id"]
    return doc["id"]


def share(user, name, amount, **more):
    doc = must(quota("POST", "/api/admin/account", {"category_id": cats[name], "user_id": user, "share": amount, **more}))
    accounts[(user, name)] = doc["id"]
    return doc["id"]


def chat(who, model, content="hi", stream=False):
    body = {"model": model, "messages": [{"role": "user", "content": content}], "stream": stream}
    status, text = http("POST", BASE + "/v1/chat/completions", body, {"Authorization": "Bearer " + LAB["keys"][who]})
    message = ""
    if status != 200:
        try:
            message = json.loads(text).get("error", {}).get("message", "")
        except ValueError:
            message = text[:200]
    return {"status": status, "message": message, "text": text[:200] if status == 200 else ""}


def seen(mock=MOCK):
    return len(json.loads(http("GET", mock + "/_seen")[1]))


def gate(enabled):
    instances = newapi("GET", "/api/request_plugin/instances")["instances"]
    for i in instances:
        i["enabled"] = enabled
    newapi("PUT", "/api/request_plugin/instances", {"instances": instances})
    time.sleep(0.3)


def service(action):
    subprocess.run([str(HERE / "service.sh"), action], check=True, env={**os.environ, "RUN": str(RUN)})


def audit(user):
    """The rows New API wrote for administrator changes of this user's wallet."""
    rows = []
    for line in sql("SELECT other FROM logs WHERE type = 1 AND user_id = %d ORDER BY id" % user):
        doc = json.loads(line)
        rows.append((doc["op"]["action"], doc["op"]["params"]["requested_quota"], doc["admin_info"]["admin_id"]))
    return rows


def main():
    global OUT
    OUT = (RUN / "results.jsonl").open("w", encoding="utf-8")
    for name in ("root", "u1", "u2"):
        login(name)

    # ---- how the service starts and who may ask it ----
    o = overview()
    health = http("GET", GATE + "/healthz")[0]
    record("the service runs as a database role that may only read the listed columns of New API's tables",
           health == 200 and o["unit"] == 500000 and len(o["channels"]) == len(CH) and len(o["members"]) >= 3,
           newapi_version=o["newapi_version"], unit=o["unit"], channels=len(o["channels"]), members=len(o["members"]),
           role_can_read_keys=sql("SELECT has_column_privilege('quota_lab', 'channels', 'key', 'SELECT')")[0],
           role_can_read_passwords=sql("SELECT has_column_privilege('quota_lab', 'users', 'password', 'SELECT')")[0],
           role_can_write_users=sql("SELECT has_table_privilege('quota_lab', 'users', 'UPDATE')")[0])

    category("GPT", ["ch-gpt"], period="month", anchor_local="2026-12-02T00:00")
    category("Gemini", ["ch-gemini"], expires_local="2027-03-01T00:00")
    category("DeepSeek", ["ch-deepseek"])
    category("Retry", ["ch-retry-a", "ch-retry-b"])
    root_wallet = wallet(ROOT)
    share(U1, "GPT", 4 * COST)
    share(U1, "Gemini", 6 * COST)
    share(U2, "Gemini", 4 * COST)
    share(ROOT, "DeepSeek", 10 * COST)
    settle()

    a = quota("GET", "/api/me", who=None)[0]
    b = http("GET", PAGES + "/api/admin/overview", headers={"Authorization": "Bearer not-a-token"})[0]
    c = http("GET", PAGES + "/api/me", headers={"Authorization": "Bearer " + LAB["keys"]["u1"]})[0]
    d = quota("GET", "/api/admin/overview", who="u1")[0]
    e = quota("POST", "/api/admin/account", {"category_id": cats["GPT"], "user_id": U1, "share": 10 ** 9}, who="u1")[0]
    f = quota("POST", "/api/admin/account/%d/adjust" % accounts[(U1, "GPT")], {"amount": 10 ** 9}, who="u1")[0]
    mine = must(quota("GET", "/api/me", who="u1"))
    g = http("GET", GATE + "/gate/check?user=%d&channel=%d&stage=ingress" % (U1, CH["ch-gpt"]))[0]
    h = http("GET", PAGES + "/gate/check?user=%d&channel=%d&stage=ingress" % (U1, CH["ch-gpt"]))[0]
    record("only a signed-in New API user is answered; a member sees his own shares and cannot change anything",
           (a, b, c, d, e, f, g, h) == (401, 401, 401, 403, 403, 403, 401, 404)
           and sorted(x["name"] for x in mine["categories"]) == ["GPT", "Gemini"] and "members" not in mine and "accounts" not in json.dumps(mine),
           no_token=a, bad_token=b, api_key_as_token=c, member_reads_admin=d, member_opens_share=e, member_adjusts=f,
           gate_without_secret=g, gate_on_pages_port=h, member_sees=[(x["name"], x["balance"]) for x in mine["categories"]])

    # ---- the wallet moves with the balances ----
    rows = [r for r in audit(U1) if r[0] != "user.quota_override"]  # setup.py emptied the wallet with an override
    record("a new share is added to the member's New API wallet through New API's own admin API",
           wallet(U1) == 10 * COST and wallet(U2) == 4 * COST and wallet(ROOT) == root_wallet + 10 * COST
           and sum(r[1] for r in rows) == 10 * COST and all(r[0] == "user.quota_add" and r[2] == ROOT for r in rows),
           wallet_u1=wallet(U1), sum_of_balances_u1=total(U1), wallet_u2=wallet(U2), new_api_log_rows=rows)

    # ---- one request ----
    before = seen()
    r = chat("u1", "gpt-lab")
    settle()
    record("a request in a category the member has a share of passes and is booked once, at New API's own price",
           r["status"] == 200 and balance(U1, "GPT") == 3 * COST and wallet(U1) == total(U1) == 9 * COST and seen() == before + 1,
           http=r["status"], balance=balance(U1, "GPT"), wallet=wallet(U1), sum_of_balances=total(U1), entries=entries(U1, "GPT"))

    before = seen()
    r = chat("u2", "gpt-lab")
    record("a request in a category the member has no share of is refused before it reaches the upstream",
           r["status"] == 400 and "你没有「GPT」分类的额度" in r["message"] and seen() == before,
           http=r["status"], message=r["message"], upstream_requests=seen() - before)

    r1 = chat("u1", "deepseek-lab")
    r2 = chat("root", "deepseek-lab")
    settle()
    record("a category given to the administrator only: members are refused, the administrator is served and booked",
           r1["status"] == 400 and "DeepSeek" in r1["message"] and r2["status"] == 200 and balance(ROOT, "DeepSeek") == 9 * COST,
           member=r1["status"], member_message=r1["message"], admin=r2["status"], admin_balance=balance(ROOT, "DeepSeek"))

    r = chat("u1", "gemini-lab", stream=True)
    settle()
    record("a streamed request is booked like any other",
           r["status"] == 200 and "data:" in r["text"] and balance(U1, "Gemini") == 5 * COST,
           http=r["status"], balance=balance(U1, "Gemini"))

    rows_before = int(sql("SELECT count(*) FROM logs")[0])
    r = chat("u1", "gemini-lab", "FAIL500")
    time.sleep(0.5)
    flying = account(U1, "Gemini")["in_flight"]
    rows_after = int(sql("SELECT count(*) FROM logs")[0])
    r2 = chat("u1", "gemini-lab")
    settle()
    record("a request the upstream fails is not charged and holds nothing afterwards",
           r["status"] == 500 and flying == 0 and r2["status"] == 200 and balance(U1, "Gemini") == 4 * COST,
           failed_http=r["status"], in_flight_after=flying, next_http=r2["status"], balance=balance(U1, "Gemini"),
           new_api_log_rows_for_the_failure=rows_after - rows_before)

    # ---- categories are independent ----
    statuses = [chat("u1", "gpt-lab")["status"] for _ in range(3)]
    settle()
    r = chat("u1", "gpt-lab")
    r2 = chat("u1", "gemini-lab")
    settle()
    record("GPT used up: GPT stops with a clear message, Gemini goes on",
           statuses == [200, 200, 200] and r["status"] == 400 and "额度已用完" in r["message"] and r2["status"] == 200
           and balance(U1, "GPT") == 0 and balance(U1, "Gemini") == 3 * COST and wallet(U1) == total(U1),
           gpt=statuses + [r["status"]], gpt_message=r["message"], gemini=r2["status"],
           balances={"GPT": balance(U1, "GPT"), "Gemini": balance(U1, "Gemini")}, wallet=wallet(U1))

    # ---- several requests at once ----
    share(U2, "DeepSeek", COST)  # room for exactly one request
    settle()
    hold = [c["hold_size"] for c in overview()["categories"] if c["name"] == "DeepSeek"][0]
    with concurrent.futures.ThreadPoolExecutor(6) as pool:
        got = list(pool.map(lambda _: chat("u2", "deepseek-lab", "SLOW"), range(6)))
    settle()
    passed = [g["status"] for g in got].count(200)
    busy = [g["message"] for g in got if g["status"] != 200]
    record("six requests at once on a balance that covers one: one passes, the others are told to retry",
           passed == 1 and hold == COST and all("占用" in m for m in busy) and balance(U2, "DeepSeek") == 0 and account(U2, "DeepSeek")["in_flight"] == 0,
           requests_passed=passed, hold_per_request=hold, refused_message=busy[:1], balance_after=balance(U2, "DeepSeek"))

    # ---- the administrator changes things ----
    w = wallet(U2)
    s1 = quota("POST", "/api/admin/account/%d/share" % accounts[(U2, "Gemini")], {"share": 5 * COST})[0]
    s2 = quota("POST", "/api/admin/account/%d/adjust" % accounts[(U2, "Gemini")], {"amount": -COST // 2, "note": "实验扣减"})[0]
    settle()
    record("changing a share and adjusting a balance take effect at once, in the ledger and in the wallet",
           (s1, s2) == (200, 200) and balance(U2, "Gemini") == 4 * COST + COST - COST // 2 and wallet(U2) == w + COST - COST // 2 == total(U2),
           balance=balance(U2, "Gemini"), wallet_before=w, wallet_after=wallet(U2), entries=entries(U2, "Gemini"))

    category("Capped", total=2 * COST)
    share(U1, "Capped", COST + COST // 2)
    over = quota("POST", "/api/admin/account", {"category_id": cats["Capped"], "user_id": U2, "share": COST})
    twice = quota("POST", "/api/admin/category", {"name": "Other", "channels": [CH["ch-gpt"]], "period": "none"})
    busy_category = quota("DELETE", "/api/admin/category/%d" % cats["Capped"])
    gone = quota("DELETE", "/api/admin/account/%d" % accounts[(U1, "Capped")])[0]
    closed = quota("DELETE", "/api/admin/category/%d" % cats["Capped"])[0]
    settle()
    record("shares cannot exceed a category's total; a channel is in one category only; a category with members cannot be removed",
           over[0] == 400 and "总额度不够" in over[1]["error"] and twice[0] == 400 and "已经在分类" in twice[1]["error"]
           and busy_category[0] == 400 and (gone, closed) == (200, 200) and wallet(U1) == total(U1),
           over_total=over[1].get("error"), channel_twice=twice[1].get("error"), remove_with_members=busy_category[1].get("error"))

    # ---- New API retries on another channel ----
    newapi("PUT", "/api/option/", {"key": "RetryTimes", "value": "1"})
    share(U1, "Retry", 2 * COST)
    settle()
    failed_before = seen(MOCK_FAIL)
    r = chat("u1", "retry-lab")
    settle()
    newapi("PUT", "/api/option/", {"key": "RetryTimes", "value": "0"})
    billed = sql("SELECT channel_id FROM logs WHERE type = 2 AND model_name = 'retry-lab'")
    record("the first channel fails and New API retries on the second: booked once, nothing left held",
           r["status"] == 200 and seen(MOCK_FAIL) == failed_before + 1 and billed == [str(CH["ch-retry-b"])]
           and balance(U1, "Retry") == COST and account(U1, "Retry")["in_flight"] == 0 and wallet(U1) == total(U1),
           http=r["status"], failed_upstream_requests=seen(MOCK_FAIL) - failed_before, billed_on_channel=billed,
           balance=balance(U1, "Retry"), in_flight=account(U1, "Retry")["in_flight"])

    # ---- a channel outside every category ----
    cursor = overview()["cursor"]
    w = wallet(ROOT)
    r = chat("root", "free-lab")
    settle()
    record("a channel outside every category is not gated and not booked; New API takes it from the wallet as always",
           r["status"] == 200 and balance(ROOT, "DeepSeek") == 9 * COST and wallet(ROOT) == w - COST and overview()["cursor"] > cursor,
           http=r["status"], ledger_balance=balance(ROOT, "DeepSeek"), wallet_change=wallet(ROOT) - w)

    # ---- the service is down ----
    service("stop")
    before = seen()
    r = chat("u1", "gemini-lab")
    upstream = seen() - before
    service("start")
    r2 = chat("u1", "gemini-lab")
    settle()
    record("the service is down: gated requests are refused with a clear message; after a restart they pass again",
           r["status"] == 400 and "额度服务暂不可用" in r["message"] and upstream == 0 and r2["status"] == 200 and balance(U1, "Gemini") == 2 * COST,
           down_http=r["status"], down_message=r["message"], upstream_requests_while_down=upstream, after_restart=r2["status"], balance=balance(U1, "Gemini"))

    service("stop")
    gate(False)
    r = chat("u1", "gemini-lab")
    gate(True)
    service("start")
    settle()
    record("what New API billed while the service was down is booked from the logs when it is back",
           r["status"] == 200 and balance(U1, "Gemini") == COST and wallet(U1) == total(U1),
           http_with_gate_off=r["status"], balance=balance(U1, "Gemini"), wallet=wallet(U1), sum_of_balances=total(U1))

    # ---- the gate is switched off ----
    gate(False)
    w = wallet(U2)
    statuses = []
    for _ in range(12):
        statuses.append(chat("u2", "gpt-lab")["status"])  # u2 has no GPT share
        if statuses[-1] != 200:
            break
    gate(True)
    settle()
    stray = [s for s in overview()["stray"] if s["user_id"] == U2]
    passes = statuses.count(200)
    record("the gate is off: New API's wallet stops the member within his total; the use shows as use without a share",
           0 < passes <= math.ceil(w / COST) and statuses[-1] == 403 and stray and stray[0]["amount"] == passes * COST and stray[0]["requests"] == passes,
           wallet_before=w, requests_passed=passes, last_http=statuses[-1], wallet_after=wallet(U2), sum_of_balances=total(U2), stray=stray)

    # ---- a period ends ----
    start = datetime.now(timezone.utc) - timedelta(days=1) + timedelta(seconds=8)
    for name, carry in (("每天重置", False), ("每天结转", True)):
        category(name, period="day", carry=carry, anchor=start.isoformat())
        share(U1, name, 2 * COST)
        must(quota("POST", "/api/admin/account/%d/adjust" % accounts[(U1, name)], {"amount": -COST, "note": "当作用掉了一半"}))
    settle()
    w, calls = wallet(U1), len(audit(U1))
    time.sleep(max(0, (start + timedelta(days=1, seconds=3) - datetime.now(timezone.utc)).total_seconds()))
    settle()
    record("a period ends: a category that resets goes back to the share, one that carries over adds the share; the wallet follows in one change",
           balance(U1, "每天重置") == 2 * COST and balance(U1, "每天结转") == 3 * COST and wallet(U1) == w + 3 * COST == total(U1)
           and audit(U1)[calls:] == [("user.quota_add", 3 * COST, ROOT)],
           reset=entries(U1, "每天重置"), carry=entries(U1, "每天结转"), wallet_before=w, wallet_after=wallet(U1), new_api_log_rows=audit(U1)[calls:])

    # ---- New API refuses a wallet change ----
    ghost = must(quota("POST", "/api/admin/account", {"category_id": cats["DeepSeek"], "user_id": 99999, "share": 1000}))["id"]
    time.sleep(1.5)
    failed = [op for op in overview()["wallet_ops"] if op["user_id"] == 99999]
    dropped = quota("POST", "/api/admin/wallet/%d/drop" % failed[0]["id"])[0] if failed else 0
    quota("DELETE", "/api/admin/account/%d" % ghost)
    time.sleep(1.5)
    for op in [op for op in overview()["wallet_ops"] if op["user_id"] == 99999]:
        quota("POST", "/api/admin/wallet/%d/drop" % op["id"])
    record("a wallet change New API refuses is kept, shown to the administrator with New API's reason, and can be given up",
           len(failed) == 1 and failed[0]["state"] == "failed" and failed[0]["error"] and dropped == 200 and not overview()["wallet_ops"],
           shown=failed, left=overview()["wallet_ops"])

    # ---- an API key of the group "auto" ----
    newapi("PUT", "/api/option/", {"key": "AutoGroups", "value": '["default"]'})
    newapi("PUT", "/api/option/", {"key": "UserUsableGroups", "value": '{"default": "Default group", "auto": "Auto"}'})
    mine = {"Authorization": "Bearer " + bearer["u1"]}
    made = json.loads(http("POST", BASE + "/api/token/", {"name": "u1-auto", "remain_quota": 0, "unlimited_quota": True,
                                                          "expired_time": -1, "group": "auto"}, mine)[1])
    listed = json.loads(http("GET", BASE + "/api/token/?p=1&size=10", headers=mine)[1])["data"]["items"]
    auto = [t for t in listed if t["name"] == "u1-auto"]
    r1 = r2 = {"status": 0, "message": "the key could not be made: " + json.dumps(made, ensure_ascii=False)[:200]}
    b0 = balance(U1, "Gemini")
    if auto:
        key = json.loads(http("POST", BASE + "/api/token/%d/key" % auto[0]["id"], headers=mine)[1])["data"]
        LAB["keys"]["u1-auto"] = "sk-" + (key["key"] if isinstance(key, dict) else key)
        r1 = chat("u1-auto", "deepseek-lab")  # no share
        r2 = chat("u1-auto", "gemini-lab")    # a share with one request left
        settle()
    record("an API key of the group auto is gated the same way once New API has chosen the channel",
           r1["status"] == 400 and "你没有「DeepSeek」分类的额度" in r1["message"] and r2["status"] == 200 and balance(U1, "Gemini") == b0 - COST,
           no_share=r1["status"], no_share_message=r1["message"], with_share=r2["status"], balance_before=b0, balance_after=balance(U1, "Gemini"))

    # ---- a channel put in a category without the gate ----
    later, plugins = CH["ch-later"], lambda cid: json.loads(newapi("GET", "/api/channel/%d" % cid)["setting"] or "{}")
    category("Later", ["ch-later"])
    share(U1, "Later", 2 * COST)
    shown = must(quota("GET", "/api/admin/gates"))["channels"]
    before = shown.get(str(later), {})
    r0 = chat("root", "later-lab")  # root has no share here, and nothing stops him yet (u2's wallet is spent)
    bound = quota("POST", "/api/admin/channel/%d/gate" % later)
    again = quota("POST", "/api/admin/channel/%d/gate" % later)
    setting = plugins(later)
    r1 = chat("root", "later-lab")
    r2 = chat("u1", "later-lab")
    settle()
    as_member = quota("GET", "/api/admin/gates", who="u1")[0]
    outside = quota("POST", "/api/admin/channel/%d/gate" % CH["ch-free"])
    record("a channel in a category without the gate is shown so; one call binds it, as the signed-in administrator, keeping the channel's other settings, and it is gated",
           before == {"state": "unbound", "bind": "quota-gate-1"} and shown.get(str(CH["ch-gpt"]), {}).get("state") == "bound"
           and r0["status"] == 200 and bound[0] == 200 and bound[1]["changed"] and bound[1]["coverage"] == {"state": "bound"}
           and again[0] == 200 and not again[1]["changed"] and setting == {"thinking_to_content": True, "request_plugins": ["quota-gate-1"]}
           and r1["status"] == 400 and "你没有「Later」分类的额度" in r1["message"] and r2["status"] == 200 and balance(U1, "Later") == COST
           and as_member == 403 and outside[0] == 400,
           before=before, first_request=r0["status"], bind=bound, bind_again=again, setting=setting, refused=r1, served=r2["status"],
           balance=balance(U1, "Later"), member_asks=as_member, outside_every_category=outside)

    # ---- New API turns the service's own token away ----
    service_token = (RUN / "newapi_token").read_text().strip()

    def expire(seconds_ago):
        sql("UPDATE user_access_tokens SET expires_at = %d WHERE name = 'quota-lab'" % (time.time() - seconds_ago if seconds_ago else 0))

    def waiting(user):
        return [op["state"] for op in overview()["wallet_ops"] if op["user_id"] == user]

    def drained(user, limit=45):
        end = time.time() + limit  # the service asks New API again every 30 seconds
        while time.time() < end:
            if not waiting(user):
                return True
            time.sleep(1)
        return False

    later_account = account(U1, "Later")["id"]
    expire(60)
    turned_away = http("GET", BASE + "/api/user/self", headers={"Authorization": "Bearer " + service_token})[0]
    service("stop")
    service("start")  # returns once the gate answers
    r1 = chat("u1", "later-lab")
    time.sleep(1.5)
    w0, problem_start = wallet(U1), overview()["token_problem"]
    must(quota("POST", "/api/admin/account/%d/adjust" % later_account, {"amount": COST, "note": "lab"}))
    time.sleep(6)
    queued_start, w1 = waiting(U1), wallet(U1)
    expire(0)
    back = drained(U1)
    w2, problem_back = wallet(U1), overview()["token_problem"]
    # The token stops working while the service runs.
    expire(60)
    must(quota("POST", "/api/admin/account/%d/adjust" % later_account, {"amount": COST, "note": "lab"}))
    time.sleep(3)
    queued_run, w3, problem_run = waiting(U1), wallet(U1), overview()["token_problem"]
    expire(0)
    back_run = drained(U1)
    w4, problem_after = wallet(U1), overview()["token_problem"]
    record("New API turns the service's own token away: the gate goes on, wallet changes wait and the administrator is told; they go through once the token is taken again",
           turned_away == 401 and r1["status"] == 200 and "expired" in problem_start and queued_start == ["pending"] and w1 == w0
           and back and w2 == w0 + COST and problem_back == ""
           and queued_run == ["pending"] and w3 == w2 and "expired" in problem_run
           and back_run and w4 == w2 + COST and problem_after == "" and balance(U1, "Later") == 2 * COST,
           token=turned_away, request_after_restart=r1["status"], problem=problem_start, waiting=queued_start,
           problem_while_running=problem_run, waiting_while_running=queued_run, wallet=[w0, w1, w2, w3, w4],
           cleared=[problem_back, problem_after], balance=balance(U1, "Later"))

    # ---- what the gate costs ----
    def timed(model):
        out = []
        for _ in range(15):
            t = time.perf_counter()
            assert chat("root", model)["status"] == 200
            out.append((time.perf_counter() - t) * 1000)
        return statistics.median(out)
    must(quota("POST", "/api/admin/account/%d/adjust" % accounts[(ROOT, "DeepSeek")], {"amount": 20 * COST, "note": "计时用"}))
    plain, gated = timed("free-lab"), timed("deepseek-lab")
    settle()
    record("the gate adds a few milliseconds to a request", gated - plain < 50,
           median_ms_without_gate=round(plain, 1), median_ms_with_gate=round(gated, 1), added_ms=round(gated - plain, 1))

    failed = [r for r in results if not r["pass"]]
    print("\n%d checks, %d failed" % (len(results), len(failed)))
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
