# Build with the extracted Linux release directory as the context.
FROM --platform=$BUILDPLATFORM alpine:3.23 AS layout
RUN mkdir -m 0700 /state

FROM scratch
COPY --from=layout --chown=65532:65532 /state /var/lib/helico-bridge
COPY --chmod=0755 helico-bridge /app/helico-bridge
COPY www/ /app/www/
ENV STATE_DIRECTORY=/var/lib/helico-bridge
USER 65532:65532
EXPOSE 7830
ENTRYPOINT ["/app/helico-bridge"]
