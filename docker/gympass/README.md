# gympass: studio overlap finder

https://simon-frey.com/gemeinsam-trainieren: pick your fitness memberships and your friends' memberships, then see the studios where all of you can train. The page is in German and covers all of Germany.

One container serves the page and refreshes the data itself: when `/data/studios.json` is older than `GYMPASS_REFRESH_HOURS` (720 h, i.e. monthly), a background thread scrapes, matches and writes a new file. A changed `SCOPE` in `config.py` triggers it too (the old data stays online meanwhile). A fresh volume (setup from 0) triggers a scrape on first start; the page answers 503 for `studios.json` until the first run has finished (about 30 minutes).

## Sources

All of these are the JSON APIs behind the providers' public studio finders. No headless browser is needed.

| Provider | Endpoint | Notes |
|---|---|---|
| Urban Sports Club | `urbansportsclub.com/de/studios-map?plan_type=1,2,3,6` | The city comes from the PHP session: load `/de/venues?city_id=…` with the same cookie jar first. One query returns everything within 25 km, so about 530 of the 1,970 German cities on its list are enough to reach all of them. Plans Essential < Classic < Premium < Max. |
| EGYM Wellpass | `gymfinder.int.api.egym.com/v1/gym/overview?searchFilter=wellpass` | All of Germany and Austria in one response, Austria is filtered out. `mt` holds `UNLIMITED` (normal membership) and `PLUS_1`. |
| Epassi (Hansefit) | `POST api.epassi.com/fitness-discovery-service/api/v1/studios` | Bounding box, 100 per page, at most 10,000 per query (bigger boxes get split). One plan. |
| ClassPass, Wellhub | `snapshots/*.json` | Collected by hand in a browser, because both refuse scripted requests. Both cover all of Germany (a snapshot with a `cities` list is partial, and the page says so). |

Plans are in `gympass/config.py`. `gympass/cities.json` has one place per German municipality (GeoNames, CC BY 4.0; rebuild with `tools/build_cities.py`); every studio is put into one of them.

## Matching

`gympass/match.py`: listings of different providers within 250 m become candidate pairs. Name similarity (folded umlauts, legal forms and city names removed, token and character similarity) plus distance decide `yes` / `no` / `ask`. `ask` pairs go in batches to the noirdoc LLM (`NOIRDOC_API_KEY`, OpenAI-compatible, model `NOIRDOC_MODEL`). Answers are cached in `/data/llm-cache.json`, so later runs only ask about new pairs. Clustering is greedy, strongest pair first, with at most one listing per provider in a venue.

## Share images

`gympass/og.py` draws a 1200x630 PNG for every page on request (`/gemeinsam-trainieren/og/start.png`, `/gemeinsam-trainieren/og/<comparison>[/<city>].png`) from the current data. The font (Barlow Condensed, OFL) is loaded in the Dockerfile; for a local run put the two TTF files into `web/vendor/fonts/`.

## Local run

```bash
cd docker/gympass
python3 -m gympass run --data /tmp/gympass            # scrape + match (needs: pip install cryptography pillow)
python3 -m gympass build --data /tmp/gympass          # only re-match existing raw data
mkdir -p web/vendor && curl -so web/vendor/leaflet.js https://unpkg.com/leaflet@1.9.4/dist/leaflet.js \
  && curl -so web/vendor/leaflet.css https://unpkg.com/leaflet@1.9.4/dist/leaflet.css
python3 -m gympass serve --data /tmp/gympass --no-refresh   # http://localhost:8080/gemeinsam-trainieren/
python3 -m unittest discover -s tests
```
