"""Create the restricted daily account. Does nothing if it already works."""
import json
import os
import sys
import urllib.error
import urllib.request

BASE = "http://open-webui:8080/api/v1/auths"


def post(path, body, token=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    request = urllib.request.Request(BASE + path, json.dumps(body).encode(), headers)
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            return response.status, json.load(response)
    except urllib.error.HTTPError as error:
        return error.code, {}


def login(prefix):
    return {"email": os.environ[prefix + "_EMAIL"], "password": os.environ[prefix + "_PASSWORD"]}


if post("/signin", login("USER"))[0] == 200:
    print("Daily account already exists.")
    sys.exit(0)

status, admin = post("/signin", login("ADMIN"))
if status != 200:
    sys.exit(f"Admin sign-in failed with status {status}.")

status, _ = post("/add", {**login("USER"), "name": "Researcher", "role": "user"}, admin["token"])
if status != 200:
    sys.exit(f"Creating the daily account failed with status {status}.")
print("Daily account created.")
