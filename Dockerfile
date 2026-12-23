# Build both architectures from this single Dockerfile:
#   docker build --build-arg ARCH=aarch64 --target package -t tailcat-aarch64 .
#   docker build --build-arg ARCH=armv7hf --target package -t tailcat-armv7hf .
#
# Prefer ./build.sh, which does both and collects the .eap files in ./releases.
ARG ARCH=aarch64
# tailcat's go.mod requires >= 1.27.1. 1.27.3 is the floor for TS-2026-013
# (distrusts the compromised eMudhra intermediates). Renovate bumps this pin.
ARG GO_VERSION=1.27.5
ARG SDK_VERSION=12.10.0
ARG UBUNTU_VERSION=24.04
ARG SDK_REPO=axisecp
ARG SDK=acap-native-sdk

FROM --platform=linux/amd64 golang:$GO_VERSION AS gobuilder
ARG ARCH
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY daemon ./daemon
COPY ci/go-notices.sh ./ci/
# Trim tags come from the pinned tailcat module so they track upstream bumps.
# ts_omit_ssh: this ACAP forwards to the camera's own sshd instead.
RUN set -eux; \
    tags="$(cat "$(go list -m -f '{{.Dir}}' github.com/tailscale/tailcat)/build-tags.txt"),ts_omit_ssh"; \
    if [ "$ARCH" = aarch64 ]; then export GOARCH=arm64; else export GOARCH=arm GOARM=7; fi; \
    GOOS=linux go build -mod=readonly -trimpath -tags="$tags" \
        -ldflags='-s -w' -o /out/Tailcat ./daemon; \
    GOOS=linux sh ci/go-notices.sh 'THIRD-PARTY SOFTWARE IN THE TAILCAT ACAP' \
        -tags="$tags" ./daemon > /out/THIRD_PARTY_LICENSES.txt

FROM $SDK_REPO/$SDK:$SDK_VERSION-$ARCH-ubuntu$UBUNTU_VERSION AS package
ARG ARCH
COPY app /opt/app/
COPY LICENSE /opt/app/LICENSE
COPY --from=gobuilder /out/Tailcat /opt/app/Tailcat
COPY --from=gobuilder /out/THIRD_PARTY_LICENSES.txt /opt/app/THIRD_PARTY_LICENSES.txt
WORKDIR /opt/app
# AXIS OS sends no caching rules with the .js and .css files, so after an update a
# browser could go on using those of the version before. The pages therefore ask
# for them with a fingerprint of the page files behind the name.
RUN v=$(find /opt/app/html -type f | LC_ALL=C sort | xargs cat | md5sum | cut -c1-8) && \
    find /opt/app/html -name '*.html' -exec sed -i -E "s/((href|src)=\"[^\":?#]+\.(js|css))\"/\1?v=$v\"/g" {} + && \
    grep -rqF "?v=$v" /opt/app/html

RUN sed -i "s/\"BUILDARCH\"/\"$ARCH\"/" manifest.json && \
    find . -name .DS_Store -delete && \
    # The camera shows only the package's LICENSE, so the third-party
    # licenses go into it, after the app's own license.
    { printf '\n\n==== Third-party software in this package ====\n\n'; \
      cat THIRD_PARTY_LICENSES.txt; } >> LICENSE && rm THIRD_PARTY_LICENSES.txt && \
    chmod 755 Tailcat && \
    . /opt/axis/acapsdk/environment-setup* && acap-build ./

FROM scratch
COPY --from=package /opt/app/*.eap /
