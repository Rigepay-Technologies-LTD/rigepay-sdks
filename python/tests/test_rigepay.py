import io
import json
import os
import sys
import unittest
import urllib.error

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from rigepay import Client, RigePayError, sign, verify_webhook  # noqa: E402

with open(os.path.join(os.path.dirname(__file__), "..", "..", "vectors.json")) as f:
    V = json.load(f)["signature"]


class FakeResponse:
    def __init__(self, status, body):
        self.status = status
        self._body = json.dumps(body).encode()

    def read(self):
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class BrokenBody(io.BytesIO):
    def read(self, *a):
        raise OSError("connection reset")


def scripted(responses, calls):
    def opener(req, timeout=None):
        calls.append(req)
        status, body = responses.pop(0)
        if status >= 400:
            raise urllib.error.HTTPError(req.full_url, status, "error", {}, io.BytesIO(json.dumps(body).encode()))
        return FakeResponse(status, body)

    return opener


class SignatureTests(unittest.TestCase):
    def test_matches_the_server_signer(self):
        self.assertEqual(sign(V["secret"], V["url"], V["timestamp"], V["request_id"], V["body"].encode()), V["signature"])

    def test_verify(self):
        headers = {"X-RigePay-Timestamp": V["timestamp"], "X-RigePay-Request-ID": V["request_id"], "X-RigePay-Signature": V["signature"]}
        now = lambda: int(V["timestamp"]) + 10  # noqa: E731
        body = V["body"].encode()
        self.assertTrue(verify_webhook(body, headers, V["secret"], V["url"], now=now))
        self.assertFalse(verify_webhook(body + b" ", headers, V["secret"], V["url"], now=now))
        self.assertFalse(verify_webhook(body, headers, V["secret"], V["url"].replace("?src=rigepay", ""), now=now))
        self.assertFalse(verify_webhook(body, headers, V["secret"], V["url"], now=lambda: int(V["timestamp"]) + 301))


class ClientTests(unittest.TestCase):
    def test_retry_reuses_the_idempotency_key(self):
        calls = []
        client = Client("t", opener=scripted([(503, {}), (200, {"data": {"id": "e1"}})], calls), sleep=lambda s: None)
        self.assertEqual(client.escrows.create({"reference": "r"})["id"], "e1")
        keys = [c.get_header("X-idempotency-key") for c in calls]
        self.assertEqual(len(keys), 2)
        self.assertTrue(keys[0] and keys[0] == keys[1])

    def test_errors_carry_the_code_and_are_not_retried(self):
        calls = []
        client = Client("t", opener=scripted([(409, {"code": "dispute_active", "message": "frozen"})], calls), sleep=lambda s: None)
        with self.assertRaises(RigePayError) as ctx:
            client.escrows.release("e1", milestone_id="m1")
        self.assertEqual(ctx.exception.code, "dispute_active")
        self.assertEqual(len(calls), 1)
        self.assertEqual(json.loads(calls[0].data), {"milestone_id": "m1"})

    def test_payment_status_unconfirmed_is_never_retried(self):
        calls = []
        msg = "We could not confirm this payment yet. Please check its status before trying again."
        client = Client("t", opener=scripted([(502, {"code": "PAYMENT_STATUS_UNCONFIRMED", "message": msg}), (200, {"data": {}})], calls), sleep=lambda s: None)
        with self.assertRaises(RigePayError) as ctx:
            client.escrows.create({"reference": "r"})
        self.assertEqual(ctx.exception.status, 502)
        self.assertEqual(ctx.exception.code, "PAYMENT_STATUS_UNCONFIRMED")
        self.assertEqual(ctx.exception.message, msg)
        self.assertTrue(ctx.exception.is_payment_status_unconfirmed)
        self.assertEqual(len(calls), 1)

    def test_other_502_and_503_provider_unavailable_still_retry(self):
        for first in ((502, {"code": "bad_gateway"}), (503, {"code": "PROVIDER_UNAVAILABLE"})):
            calls = []
            client = Client("t", opener=scripted([first, (200, {"data": {"id": "e1"}})], calls), sleep=lambda s: None)
            self.assertEqual(client.escrows.create({"reference": "r"})["id"], "e1")
            self.assertEqual(len(calls), 2)

    def test_unreadable_502_fails_closed_after_one_request(self):
        for mk in (lambda: BrokenBody(b"{"), lambda: io.BytesIO(b'{"code":"PAYMENT_STA'), lambda: io.BytesIO(b"<html>"), lambda: io.BytesIO(b"")):
            calls = []

            def opener(req, timeout=None):
                calls.append(req)
                raise urllib.error.HTTPError(req.full_url, 502, "error", {}, mk())

            client = Client("t", opener=opener, sleep=lambda s: None)
            with self.assertRaises(RigePayError) as ctx:
                client.escrows.create({"reference": "r"})
            self.assertEqual(ctx.exception.status, 502)
            self.assertTrue(ctx.exception.body_unreadable)
            self.assertFalse(ctx.exception.is_payment_status_unconfirmed)
            self.assertIn("unknown", ctx.exception.message)
            self.assertEqual(len(calls), 1)

    def test_unreadable_503_still_retries(self):
        calls = []

        def opener(req, timeout=None):
            calls.append(req)
            if len(calls) == 1:
                raise urllib.error.HTTPError(req.full_url, 503, "error", {}, BrokenBody(b""))
            return FakeResponse(200, {"data": {"id": "e1"}})

        client = Client("t", opener=opener, sleep=lambda s: None)
        self.assertEqual(client.escrows.create({"reference": "r"})["id"], "e1")
        self.assertEqual(len(calls), 2)

    def test_get_keeps_retrying_an_unreadable_502_but_not_the_unconfirmed_code(self):
        for mk in (lambda: BrokenBody(b""), lambda: io.BytesIO(b"<html>")):
            calls = []

            def opener(req, timeout=None):
                calls.append(req)
                if len(calls) == 1:
                    raise urllib.error.HTTPError(req.full_url, 502, "error", {}, mk())
                return FakeResponse(200, {"data": {"id": "e1"}})

            client = Client("t", opener=opener, sleep=lambda s: None)
            self.assertEqual(client.escrows.get("e1")["id"], "e1")
            self.assertEqual(len(calls), 2)
        calls = []
        client = Client("t", opener=scripted([(502, {"code": "PAYMENT_STATUS_UNCONFIRMED", "message": "m"}), (200, {"data": {}})], calls), sleep=lambda s: None)
        with self.assertRaises(RigePayError) as ctx:
            client.escrows.get("e1")
        self.assertTrue(ctx.exception.is_payment_status_unconfirmed)
        self.assertEqual(len(calls), 1)


if __name__ == "__main__":
    unittest.main()
