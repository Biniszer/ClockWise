FROM ghcr.io/zalando/spilo-18:4.1-p2
ADD --chmod=755 --checksum=sha256:ef16ca5fc079feab65c79cfdb75d80ce0d84622a3ab25b1fd2c8a3b9f1e0d9e5 https://github.com/wal-g/wal-g/releases/download/v3.0.10/wal-g-pg-22.04-amd64 /usr/local/bin/wal-g
RUN apt-get update \
  && apt-get install -y --only-upgrade brotli libbrotli1 \
  && rm -rf /var/lib/apt/lists/* \
  && wal-g --version
