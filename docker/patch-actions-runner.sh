#!/usr/bin/env bash
# Apply reviewed servicing fixes to the immutable upstream runner source.
set -euo pipefail
: "${RUNNER_SOURCE_DIR:=/runner-src}"
project="$RUNNER_SOURCE_DIR/src/Sdk/Sdk.csproj"
# Align the PKCS and ASN.1 packages with the December servicing release.
# PKCS brings in the patched Microsoft.Bcl.Cryptography dependency.
for package in System.Security.Cryptography.Pkcs System.Formats.Asn1; do
    grep -Fq "Include=\"$package\" Version=\"10.0.11\"" "$project"
    sed -i "s/Include=\"$package\" Version=\"10.0.11\"/Include=\"$package\" Version=\"10.0.16\"/" "$project"
done
# Override the transitive JSON dependency affected by the December advisories.
sed -i '/Include="System.Formats.Asn1" Version="10.0.16"/a\
    <PackageReference Include="System.Text.Json" Version="10.0.16" />' "$project"

# DevTunnels brings a vulnerable WebUtilities transitively (GHSA-x33c-w48q-qrgc).
# Pin the patched .NET 8 servicing package without changing the runner protocol.
worker="$RUNNER_SOURCE_DIR/src/Runner.Worker/Runner.Worker.csproj"
grep -Fq 'Include="Microsoft.DevTunnels.Connections" Version="1.3.51"' "$worker"
sed -i '/Include="Microsoft.DevTunnels.Connections" Version="1.3.51"/a\
    <PackageReference Include="Microsoft.AspNetCore.WebUtilities" Version="8.0.34" />' "$worker"
