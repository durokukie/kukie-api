# syntax=docker/dockerfile:1
# 멀티 아키텍처(amd64·arm64) 이미지. 빌드 단계는 빌드하는 기계의 아키텍처로 돌고(QEMU 없음),
# Go 의 교차 컴파일(GOOS·GOARCH)로 대상 아키텍처 실행 파일을 만든다. CGO 를 끄면 C 라이브러리 없이 정적으로 링크된다.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# distroless: 셸·패키지 관리자가 없는 최소 이미지. :nonroot 는 UID 65532 로 돈다.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/server /out/migrate /app/
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/app/server"]
