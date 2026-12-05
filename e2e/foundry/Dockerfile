# The v1.10.0 ARM64 image ships nonfunctional Forge and Cast binaries.
# Use the checksummed upstream release for both supported architectures.
ARG TARGETARCH
ARG FOUNDRY_VERSION=1.10.1
FROM scratch AS release-amd64
ARG FOUNDRY_VERSION
ADD --checksum=sha256:577ba5548f74748c7e75bd324a98084b8812b1a34001b5c9527c832975ad06bc https://github.com/foundry-rs/foundry/releases/download/v${FOUNDRY_VERSION}/foundry_v${FOUNDRY_VERSION}_linux_amd64.tar.gz /foundry.tar.gz

FROM scratch AS release-arm64
ARG FOUNDRY_VERSION
ADD --checksum=sha256:a040ac0f6ec0953ede57a7a130d46b43f185a5167feb69856e37ef03710b230d https://github.com/foundry-rs/foundry/releases/download/v${FOUNDRY_VERSION}/foundry_v${FOUNDRY_VERSION}_linux_arm64.tar.gz /foundry.tar.gz

FROM release-${TARGETARCH} AS release

FROM ghcr.io/foundry-rs/foundry:v1.10.1

USER root
RUN --mount=type=bind,from=release,source=/foundry.tar.gz,target=/tmp/foundry.tar.gz \
    tar -xzf /tmp/foundry.tar.gz -C /usr/local/bin forge cast
RUN install -d -o foundry -g foundry /workspace

USER foundry
WORKDIR /workspace

COPY --chown=foundry:foundry foundry.toml ./
ARG SOURCE_DIR=src
COPY --chown=foundry:foundry ${SOURCE_DIR} ./${SOURCE_DIR}

# Install the exact Solidity release into Foundry's compiler cache during the
# image build, then prove the fixture can compile offline. Project build caching
# stays disabled because every verification command runs in a fresh container.
RUN forge --version | grep -F "forge Version: 1.10.1" \
    && forge --version | grep -F "Commit SHA: 7c15a1dd0ca75f2b4d6d7961ac55aacbe5cf6378" \
    && cast --version | grep -F "Commit SHA: 7c15a1dd0ca75f2b4d6d7961ac55aacbe5cf6378" \
    && forge config --json | grep -F '"cache": false' \
    && forge build \
    && forge build --offline --force --silent

# The upstream image uses `sh -c`, which consumes only the first argument from
# an exec-form Compose command. `env` preserves every Forge argument without a
# wrapper script or shell interpolation.
ENTRYPOINT ["/usr/bin/env"]
CMD ["forge", "--version"]
