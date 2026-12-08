# Verify Release Artifacts

Starting with releases newer than v1.3.0, Liqo container images include an SBOM and a keyless Cosign signature.

## Software Bill of Materials

A Software Bill of Materials (SBOM) lists the software components detected in an image and their versions.
It helps you determine whether an image contains components affected by newly disclosed vulnerabilities.

Liqo generates an SPDX SBOM at build time and attaches it to each platform-specific image in the registry.
To download the SBOM for the AMD64 image:

```bash
export IMAGE="ghcr.io/liqotech/liqo-controller-manager:<version>"
docker buildx imagetools inspect "$IMAGE" \
  --format '{{ json (index .SBOM "linux/amd64").SPDX }}' > sbom.spdx.json
```

For the ARM64 image, replace `linux/amd64` with `linux/arm64`.

## Image Signatures

Image signatures let you verify that an image was signed by a Liqo GitHub Actions workflow and that the signature matches the image content.
Liqo uses keyless Cosign signing through GitHub OIDC.

Verify an image with:

```bash
export IMAGE="ghcr.io/liqotech/liqo-controller-manager:<version>"
cosign verify \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  --certificate-identity-regexp "^https://github.com/liqotech/liqo/" \
  "$IMAGE"
```

For stricter verification, use an image digest (`image@sha256:<digest>`) instead of a tag.
