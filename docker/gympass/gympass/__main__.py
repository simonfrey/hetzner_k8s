"""python -m gympass {serve|scrape|build} — see README.md."""
import argparse
import logging
import os

from . import pipeline, server


def main():
    ap = argparse.ArgumentParser(prog="gympass")
    ap.add_argument("cmd", choices=["serve", "scrape", "build", "run"])
    ap.add_argument("--data", default=os.environ.get("GYMPASS_DATA_DIR", "/data"))
    ap.add_argument("--web", default=os.environ.get("GYMPASS_WEB_DIR", os.path.join(os.path.dirname(__file__), "..", "web")))
    ap.add_argument("--port", type=int, default=int(os.environ.get("PORT", "8080")))
    ap.add_argument("--interval-hours", type=float, default=float(os.environ.get("GYMPASS_REFRESH_HOURS", "720")))
    ap.add_argument("--no-refresh", action="store_true", help="serve only, never scrape")
    ap.add_argument("--only", nargs="*", help="scrape only these providers (usc wellpass wellhub epassi)")
    a = ap.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")

    if a.cmd == "serve":
        server.serve(os.path.abspath(a.web), a.data, a.port, a.interval_hours * 3600, refresh=not a.no_refresh)
    elif a.cmd == "scrape":
        pipeline.scrape(a.data, a.only)
    elif a.cmd == "build":
        pipeline.build(a.data)
    else:
        pipeline.run(a.data, a.only)


if __name__ == "__main__":
    main()
