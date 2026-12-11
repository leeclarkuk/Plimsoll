# GoReleaser's image: the release binary on distroless, running the
# controller and webhook. For building from source, see Dockerfile.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/plimsoll /plimsoll
USER 65532:65532
EXPOSE 9443
ENTRYPOINT ["/plimsoll"]
CMD ["controller", "--in-cluster"]
