# Gym pass overlap finder (https://simon-frey.com/gemeinsam-trainieren): scraper + matcher +
# static web server in one small Python image. See README.md.
FROM python:3.13-slim

RUN pip install --no-cache-dir cryptography==44.0.3 pillow==11.1.0

WORKDIR /app
# Leaflet, pinned and checksummed, served from the image (no third-party JS CDN).
ADD --checksum=sha256:db49d009c841f5ca34a888c96511ae936fd9f5533e90d8b2c4d57596f4e5641a \
    https://unpkg.com/leaflet@1.9.4/dist/leaflet.js web/vendor/leaflet.js
ADD --checksum=sha256:a7837102824184820dfa198d1ebcd109ff6d0ff9a2672a074b9a1b4d147d04c6 \
    https://unpkg.com/leaflet@1.9.4/dist/leaflet.css web/vendor/leaflet.css
# Barlow Condensed (OFL) for the share images.
ADD --checksum=sha256:e74b750df582c608f35db467b711b2b60d2217618e85e60b72b42dfd00446cab \
    https://raw.githubusercontent.com/google/fonts/cffbc424fcb5505f068e47bd9e0ee9c20e0d183b/ofl/barlowcondensed/BarlowCondensed-Black.ttf web/vendor/fonts/BarlowCondensed-Black.ttf
ADD --checksum=sha256:7b619d14bc2327509a9ef32b0890f709626f7ecc9ff61191c2a4314c5499d2d9 \
    https://raw.githubusercontent.com/google/fonts/cffbc424fcb5505f068e47bd9e0ee9c20e0d183b/ofl/barlowcondensed/BarlowCondensed-SemiBold.ttf web/vendor/fonts/BarlowCondensed-SemiBold.ttf
COPY gympass/ gympass/
COPY web/ web/
COPY snapshots/ snapshots/
COPY tests/ tests/
RUN chmod -R a+rX /app && python -m unittest discover -s tests -q

ENV GYMPASS_DATA_DIR=/data GYMPASS_WEB_DIR=/app/web PORT=8080 PYTHONUNBUFFERED=1
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["python", "-m", "gympass"]
CMD ["serve"]
