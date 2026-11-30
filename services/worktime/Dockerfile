FROM rust:1.99.1-slim-trixie AS build
RUN apt-get update && apt-get install -y --no-install-recommends g++ make perl && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY contracts contracts
COPY services/worktime services/worktime
WORKDIR /src/services/worktime
ENV SQLX_OFFLINE=true
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/services/worktime/target \
    cargo build --release --locked --bin worktime && cp target/release/worktime /worktime

FROM gcr.io/distroless/cc-debian13:nonroot
COPY --from=build /worktime /worktime
ENTRYPOINT ["/worktime"]
