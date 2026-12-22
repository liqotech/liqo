FROM alpine/k8s:1.31.3@sha256:7f485a380b3b890b8f4d0de63e242b79db728ef1e0fc5ae30d30cbe5f9e2d242

# Copy CRD files
COPY deployments/liqo/charts/liqo-crds/crds/*.yaml /crds/

# Copy the run script
COPY build/liqo-crd-upgrade/run.sh /run.sh
RUN chmod +x /run.sh

# Set the entrypoint
ENTRYPOINT ["/run.sh"]
