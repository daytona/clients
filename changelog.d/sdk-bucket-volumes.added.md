**Bucket volumes from the SDKs** — `volumes.create()` takes `bucket`
(Python `BucketOptions`, TypeScript `BucketOptions`, Go
`CreateVolumeOptions.Bucket`) to mount an existing S3-compatible bucket as a
bucket volume: its name, optional endpoint, region, prefix and path-style
addressing, and either two project secret names (`access_key_secret` /
`secret_key_secret`, `accessKeySecret` / `secretKeySecret`, `AccessKeySecret` /
`SecretKeySecret`) or an IAM role ARN. The volume type defaults to `bucket`. A
role ARN together with the secret names, one secret name alone, or a size with a
bucket is refused before any request, as the CLI's `volume create` does.
