FROM python:3.14-slim

ARG PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple/

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_INDEX_URL=${PIP_INDEX_URL}

WORKDIR /app

COPY workers/retrieval/requirements.txt ./retrieval-requirements.txt
COPY workers/parser/requirements.txt ./parser-requirements.txt
RUN pip install --no-cache-dir -r retrieval-requirements.txt -r parser-requirements.txt

COPY config /app/config
COPY workers /app/workers
COPY core /app/core
COPY domains /app/domains

EXPOSE 8081

CMD ["python", "-m", "uvicorn", "workers.retrieval.app:app", "--host", "0.0.0.0", "--port", "8081"]
