FROM ghcr.io/foundry-rs/foundry:v1.10.1

USER root
RUN install -d -o foundry -g foundry /workspace

USER foundry
WORKDIR /workspace

COPY --chown=foundry:foundry foundry.toml ./
ARG SOURCE_DIR=src
COPY --chown=foundry:foundry ${SOURCE_DIR} ./${SOURCE_DIR}

# Install the exact Solidity release into Foundry's compiler cache during the
# image build, then prove the fixture can compile offline. Project build caching
# stays disabled because every verification command runs in a fresh container.
RUN forge config --json | grep -F '"cache": false' \
    && forge build \
    && forge build --offline --force --silent

# The upstream image uses `sh -c`, which consumes only the first argument from
# an exec-form Compose command. `env` preserves every Forge argument without a
# wrapper script or shell interpolation.
ENTRYPOINT ["/usr/bin/env"]
CMD ["forge", "--version"]
