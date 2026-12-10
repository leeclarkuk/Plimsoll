# Built from a binary made by `make image` (Lift is a local replace until
# its pkg/ move is released, so the build runs outside Docker).
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETARCH
COPY bin/linux-${TARGETARCH}/plimsoll /plimsoll
USER 65532:65532
ENTRYPOINT ["/plimsoll"]
