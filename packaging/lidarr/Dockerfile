# Compile against the exact host API used by the integration test.
ARG LIDARR=lscr.io/linuxserver/lidarr@sha256:b17eb947b386124f9cf3427ccbd1be17a2687ca7c00b176fa551eff4f100171d
FROM ${LIDARR} AS host
FROM mcr.microsoft.com/dotnet/sdk:10.0 AS build
WORKDIR /plugin
RUN git init -q && git fetch --depth=1 https://github.com/allquiet-hub/Lidarr.Plugin.Slskd.git 5bd351ec1f4c4e739ae3a7724294df2ef6e4b15d && git checkout --detach FETCH_HEAD
COPY repeat-grab.patch .
RUN git apply repeat-grab.patch
COPY --from=host /app/lidarr/bin/Lidarr.Core.dll /app/lidarr/bin/Lidarr.Common.dll /app/lidarr/bin/NLog.dll /app/lidarr/bin/FluentValidation.dll /app/lidarr/bin/Newtonsoft.Json.dll /refs/
# Build outside the upstream solution, which expects a full Lidarr checkout.
RUN cp -r src/Lidarr.Plugin.Slskd /plugin-src
WORKDIR /plugin-src
COPY Lidarr.Plugin.Slskd.csproj .
RUN dotnet build -c Release -o /out
COPY tests /tests
RUN dotnet run --project /tests -c Release

FROM scratch
COPY --from=build /out/Lidarr.Plugin.Slskd.dll /
