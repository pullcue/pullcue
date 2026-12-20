# PullCue's image. GoReleaser builds the binaries and hands this file a
# context holding them at linux/<arch>/pullcue, with LICENSE, COPYRIGHT and
# THIRD_PARTY_LICENSES. Nothing is compiled here.
# The base is pinned by digest, so every build of a commit has the same
# base. Dependabot proposes each new one as a pull request.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

LABEL org.opencontainers.image.licenses="AGPL-3.0-only"

ARG TARGETPLATFORM

COPY $TARGETPLATFORM/pullcue /usr/bin/pullcue
COPY --chmod=a=rX LICENSE COPYRIGHT THIRD_PARTY_LICENSES /licenses/

# The base image runs as its unprivileged user, nonroot, so WORKDIR makes
# /data, which holds pullcue.db, owned by that user.
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/bin/pullcue"]
