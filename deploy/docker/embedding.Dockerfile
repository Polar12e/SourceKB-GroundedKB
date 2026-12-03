FROM python:3.14-slim

ARG PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple/

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    EMBEDDING_MODEL_DIR=/models

WORKDIR /app
COPY workers/embedding/requirements*.txt ./
RUN pip install --index-url "$PIP_INDEX_URL" --no-cache-dir -r requirements-api.txt
COPY workers/embedding /app/workers/embedding

CMD ["python", "-m", "uvicorn", "workers.embedding.api:app", "--host", "0.0.0.0", "--port", "8086"]
