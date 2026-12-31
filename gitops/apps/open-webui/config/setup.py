"""Create the restricted daily account and the shared knowledge, and give the
models their tools.

Runs after every sync and changes only what is missing, so documents and
settings that the admin has added stay as they are.
"""
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

BASE = "http://open-webui:8080/api"
KNOWLEDGE = "Security Knowledge"
LOOKUP = "server:security"  # TOOL_SERVER_CONNECTIONS in deployment.yaml
EVERYONE_READS = [{"principal_type": "user", "principal_id": "*", "permission": "read"}]


def call(path, body=None, token=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    data = None if body is None else json.dumps(body).encode()
    try:
        with urllib.request.urlopen(urllib.request.Request(BASE + path, data, headers), timeout=60) as response:
            return response.status, json.load(response)
    except urllib.error.HTTPError as error:
        return error.code, {}


def need(what, result):
    status, answer = result
    if status != 200 or not answer:
        sys.exit(f"{what} failed with status {status}.")
    return answer


def login(prefix):
    return {"email": os.environ[prefix + "_EMAIL"], "password": os.environ[prefix + "_PASSWORD"]}


def daily_account(token):
    if call("/v1/auths/signin", login("USER"))[0] == 200:
        print("Daily account already exists.")
        return
    need("Creating the daily account", call("/v1/auths/add", {**login("USER"), "name": "Researcher", "role": "user"}, token))
    print("Daily account created.")


def shared_knowledge(token):
    """One collection that all accounts can read and only admins can change."""
    query = urllib.parse.urlencode({"query": KNOWLEDGE})
    found = need("Looking for the knowledge", call("/v1/knowledge/search?" + query, token=token))
    for item in found["items"]:
        if item["name"] == KNOWLEDGE:
            print("Shared knowledge already exists.")
            return item["id"]
    created = need("Creating the knowledge", call("/v1/knowledge/create", {
        "name": KNOWLEDGE,
        "description": "Techniques, schemas and references for security research. Shared by all accounts.",
        "access_grants": EVERYONE_READS,
    }, token))
    print("Shared knowledge created.")
    return created["id"]


def attach(knowledge_id, token):
    """Attach the collection and the lookup tools to every model from noirdoc.

    An entry with the same id as the model adds to it, so the picker shows no
    extra models. Everything that is not set here comes from the defaults in
    deployment.yaml.
    """
    entry = {"type": "collection", "id": knowledge_id, "name": KNOWLEDGE}
    listed = need("Listing the models", call("/models", token=token))["data"]
    models = [m for m in listed if not m.get("preset") and not m.get("arena")]
    if not models:
        sys.exit("There are no models yet.")
    for model in models:
        status, row = call("/v1/models/model?" + urllib.parse.urlencode({"id": model["id"]}), token=token)
        if status == 404:
            need("Attaching to " + model["id"], call("/v1/models/create", {
                "id": model["id"], "name": model["name"], "base_model_id": None, "params": {},
                "meta": {"knowledge": [entry], "toolIds": [LOOKUP]}, "access_grants": EVERYONE_READS,
            }, token))
            print("Attached to", model["id"])
            continue
        if status != 200 or not row:
            sys.exit(f"Reading {model['id']} failed with status {status}.")
        attached = row["meta"].get("knowledge") or []
        tools = row["meta"].get("toolIds") or []
        has_knowledge = any(k.get("id") == knowledge_id for k in attached)
        if has_knowledge and LOOKUP in tools:
            print("Already attached to", model["id"])
            continue
        if not has_knowledge:
            row["meta"]["knowledge"] = attached + [entry]
        if LOOKUP not in tools:
            row["meta"]["toolIds"] = tools + [LOOKUP]
        fields = ("id", "name", "base_model_id", "params", "meta", "access_grants", "is_active")
        need("Attaching to " + model["id"], call("/v1/models/model/update", {f: row[f] for f in fields if f in row}, token))
        print("Attached to", model["id"])


if __name__ == "__main__":
    admin = need("Admin sign-in", call("/v1/auths/signin", login("ADMIN")))["token"]
    daily_account(admin)
    attach(shared_knowledge(admin), admin)
