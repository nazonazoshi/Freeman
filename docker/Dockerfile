# syntax=docker/dockerfile:1

FROM golang:1.27-bookworm AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY locales ./locales
COPY web ./web

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/freeman ./cmd/freeman

FROM node:22-bookworm-slim AS runtime

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      bash \
      curl \
      git \
      jq \
      ripgrep \
      python3 \
      python3-venv \
      chromium \
      fonts-noto-cjk \
      tzdata \
    && rm -rf /var/lib/apt/lists/*

# chrome-devtools-mcp を事前インストールして初回起動のタイムアウトを回避
RUN npm install -g chrome-devtools-mcp@latest \
    && npm cache clean --force

# node:22-bookworm-slim 既存の node ユーザー (UID/GID 1000) を freeman にリネーム
RUN usermod -l freeman -d /home/freeman -m node \
    && groupmod -n freeman node \
    && mkdir -p /home/freeman/.freeman /workspace \
    && chown -R freeman:freeman /home/freeman /workspace \
    && git config --system --add safe.directory /workspace

COPY --from=builder /out/freeman /usr/local/bin/freeman
# 名前付きボリューム freeman_home の初回作成時に初期設定としてコピーされる
COPY --chown=freeman:freeman docker/config.example.json /home/freeman/.freeman/config.json
RUN chmod 600 /home/freeman/.freeman/config.json

USER freeman
WORKDIR /workspace

ENV FREEMAN_HOME=/home/freeman/.freeman

EXPOSE 8108

CMD ["freeman", "--addr", "0.0.0.0:8108"]
