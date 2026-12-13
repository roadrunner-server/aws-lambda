# RoadRunner on AWS Lambda

This example sends API Gateway HTTP API events (payload format 2.0) to a PHP PSR-7 worker. The embedded `.rr.yaml` starts `php public/index.php`.

Build the `bootstrap` executable for Lambda on x86_64 from the repository root:

```sh
env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -o bootstrap .
```

## Forms and file uploads

The adapter decodes the request body when `isBase64Encoded` is true. For POST, PUT, and PATCH requests, it parses `application/x-www-form-urlencoded` and `multipart/form-data`.

- Read form fields with `$request->getParsedBody()`. Names such as `user[name]` and `tags[]` produce nested arrays.
- Read uploaded files with `$request->getUploadedFiles()`. Move or copy files you need to keep before the worker responds. The adapter removes temporary files after the invocation.
- Read query parameters separately with `$request->getQueryParams()`.

Other content types pass through as raw bytes. Invalid base64, malformed forms, and conflicting field names such as `a=1&a[b]=2` return HTTP 400 before the worker runs.
