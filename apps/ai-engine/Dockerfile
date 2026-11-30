# syntax=docker/dockerfile:1
FROM ghcr.io/astral-sh/uv:0.13.9 AS uv
FROM python:3.12-alpine3.24@sha256:c5ba3deef00c7758561a0f03c26f44f10589263d40e732b8748e0d1f38f6dd89 AS python-base
RUN apk upgrade --no-cache
FROM python-base AS build
WORKDIR /app
COPY --from=uv /uv /bin/uv
ENV UV_PYTHON_DOWNLOADS=never UV_LINK_MODE=copy
COPY pyproject.toml uv.lock ./
RUN uv sync --locked --no-dev --no-install-project
COPY connectors/ connectors/
COPY render/ render/
COPY server/ server/
RUN uv sync --locked --no-dev --no-editable

FROM python-base
# WeasyPrint's native stack: Pango (text layout pulls cairo/fontconfig)
# and the DejaVu family the document CSS requests.
RUN apk add --no-cache pango font-dejavu
ENV PATH="/app/.venv/bin:$PATH" PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 HOST=0.0.0.0
# The non-root user has no HOME — fontconfig needs a writable cache dir.
ENV XDG_CACHE_HOME=/tmp
WORKDIR /app
COPY --from=build /app/.venv /app/.venv
USER 65532:65532
EXPOSE 8000
ENTRYPOINT ["python", "-m", "server"]
