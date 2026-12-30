"""Independent multipart client for the loopback test proxy, without HTTP retries."""
import http.client
import json
import os
from uuid import uuid4


def deliver(token, files, key, gate=None):
    if os.environ.get("AFR_TESTING") != "1" or os.environ["AFR_URL"] != "http://127.0.0.1":
        raise RuntimeError("Only available on the disposable browser network")
    boundary = uuid4().hex
    payload = b"".join(
        (f'--{boundary}\r\nContent-Disposition: form-data; name="files"; filename="{name}"\r\n'
         "Content-Type: application/octet-stream\r\n\r\n").encode() + data + b"\r\n"
        for name, data in files
    ) + f"--{boundary}--\r\n".encode()
    client = http.client.HTTPConnection("127.0.0.1", timeout=45)
    try:
        if gate:
            gate.wait(timeout=45)
        client.request("POST", "/api/v1/files", body=payload, headers={
            "Content-Type": "multipart/form-data; boundary=" + boundary,
            "Authorization": "Bearer " + token, "Idempotency-Key": key,
        })
        response = client.getresponse()
        assert response.status == 202, (key, response.status)
        return json.load(response)
    finally:
        client.close()
