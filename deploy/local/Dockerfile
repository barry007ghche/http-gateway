FROM scratch
ARG TARGET
COPY bin/${TARGET} /service
COPY deploy/local/policy/ /policy/
USER 65532:65532
ENTRYPOINT ["/service"]
