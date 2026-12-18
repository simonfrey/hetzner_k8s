# gympass: studio overlap finder

https://simon-frey.com/gympass: pick your fitness memberships and your friends' memberships, then see the studios where all of you can train.

One container serves the page and refreshes the data itself: when `/data/studios.json` is older than `GYMPASS_REFRESH_HOURS` (720 h, i.e. monthly), a background thread scrapes, matches and writes a new file. A fresh volume (setup from 0) triggers a scrape on first start; the page answers 503 for `studios.json` until the first run has finished (about 10 minutes).

## Sources

All of these are the JSON APIs behind the providers' public studio finders. No headless browser is needed.

| Provider | Endpoint | Notes |
|---|---|---|
| Urban Sports Club | `urbansportsclub.com/de/studios-map?plan_type=1,2,3,6` | The city comes from the PHP session: load `/de/venues?city_id=…` with the same cookie jar first. Plans Essential < Classic < Premium < Max. |
| EGYM Wellpass | `gymfinder.int.api.egym.com/v1/gym/overview?searchFilter=wellpass` | All of Germany and Austria in one response. `mt` holds `UNLIMITED` (normal membership) and `PLUS_1`. |
| Epassi (Hansefit) | `POST api.epassi.com/fitness-discovery-service/api/v1/studios` | Bounding box, 100 per page, at most 10,000 per query (bigger boxes get split). One plan. |
| Wellhub | `mep-partner-bff.wellhub.com/v4/search` | Query AES-encrypted with the passphrase from the site's public JS. The 200 nearest per point, so it runs as a quadtree per city. **Returns 403 to this scraper's User-Agent** (see DECISIONS.md); the run continues without Wellhub. |

Cities and plans are in `gympass/config.py`.

## Matching

`gympass/match.py`: listings of different providers within 250 m become candidate pairs. Name similarity (folded umlauts, legal forms and city names removed, token and character similarity) plus distance decide `yes` / `no` / `ask`. `ask` pairs go in batches to the noirdoc LLM (`NOIRDOC_API_KEY`, OpenAI-compatible, model `NOIRDOC_MODEL`). Answers are cached in `/data/llm-cache.json`, so later runs only ask about new pairs. Clustering is greedy, strongest pair first, with at most one listing per provider in a venue.

## Local run

```bash
cd docker/gympass
python3 -m gympass run --data /tmp/gympass            # scrape + match (needs: pip install cryptography)
python3 -m gympass build --data /tmp/gympass          # only re-match existing raw data
mkdir -p web/vendor && curl -so web/vendor/leaflet.js https://unpkg.com/leaflet@1.9.4/dist/leaflet.js \
  && curl -so web/vendor/leaflet.css https://unpkg.com/leaflet@1.9.4/dist/leaflet.css
python3 -m gympass serve --data /tmp/gympass --no-refresh   # http://localhost:8080/gympass/
python3 -m unittest discover -s tests
```
