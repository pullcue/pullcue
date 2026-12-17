# PullCue's image. GoReleaser builds the binaries and hands this file a
# context holding them at linux/<arch>/pullcue, with LICENSE and
# THIRD_PARTY_LICENSES. Nothing is compiled here.
FROM gcr.io/distroless/static-debian12:nonroot

ARG TARGETPLATFORM

COPY $TARGETPLATFORM/pullcue /usr/bin/pullcue
COPY --chmod=a=rX LICENSE THIRD_PARTY_LICENSES /licenses/

# The base image runs as its unprivileged user, nonroot, so WORKDIR makes
# /data, which holds pullcue.db, owned by that user.
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/bin/pullcue"]
