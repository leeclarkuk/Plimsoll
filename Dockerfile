# Built from a binary made by `make image`. The build runs outside Docker so
# it can use your own access to the Lift module while that repo is private.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETARCH
COPY bin/linux-${TARGETARCH}/plimsoll /plimsoll
USER 65532:65532
ENTRYPOINT ["/plimsoll"]
