# The v1.10.0 ARM64 image ships nonfunctional Forge and Cast binaries.
# Use the checksummed upstream release for both supported architectures.
ARG TARGETARCH
ARG FOUNDRY_VERSION=1.10.0
FROM scratch AS release-amd64
ARG FOUNDRY_VERSION
ADD --checksum=sha256:90729233bd9a683b872783ae2e3217fb56876fa2a3c37185f13e39dca8525041 https://github.com/foundry-rs/foundry/releases/download/v${FOUNDRY_VERSION}/foundry_v${FOUNDRY_VERSION}_linux_amd64.tar.gz /foundry.tar.gz

FROM scratch AS release-arm64
ARG FOUNDRY_VERSION
ADD --checksum=sha256:1ab8802cd11919914ee36ac57c6ca19b27a4b9b0a749f6fe2b9771f78fc83ec0 https://github.com/foundry-rs/foundry/releases/download/v${FOUNDRY_VERSION}/foundry_v${FOUNDRY_VERSION}_linux_arm64.tar.gz /foundry.tar.gz

FROM release-${TARGETARCH} AS release

FROM ghcr.io/foundry-rs/foundry:v1.10.0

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
RUN forge --version | grep -F "forge Version: 1.10.0" \
    && forge --version | grep -F "Commit SHA: 083e22994195d6a7e3ad3104d0b57f478c9b9062" \
    && cast --version | grep -F "Commit SHA: 083e22994195d6a7e3ad3104d0b57f478c9b9062" \
    && forge config --json | grep -F '"cache": false' \
    && forge build \
    && forge build --offline --force --silent

# The upstream image uses `sh -c`, which consumes only the first argument from
# an exec-form Compose command. `env` preserves every Forge argument without a
# wrapper script or shell interpolation.
ENTRYPOINT ["/usr/bin/env"]
CMD ["forge", "--version"]
