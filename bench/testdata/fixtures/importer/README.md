# importer

An HTTP service that adds the rows of a CSV file to a store.

```
POST /import
Idempotency-Key: 5f1c…      optional, chosen by the client

sku,quantity
```

The reply is `{"imported": 2}`, with the number of rows in the request. An error is `{"error": "…"}`: status 400 for a file that cannot be read, 500 when the rows could not be saved.

A request without `Idempotency-Key` is always imported. A client that got no reply sends the same request again with the same key.
