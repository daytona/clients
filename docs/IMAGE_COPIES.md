# Copy an image once between projects

Use an organization API key with `copy:images`. An Admin must choose a
future expiration date when granting this permission. If you create the
key through the API, supply `expires_at` even when requesting other
permissions on the same key.
The grant can copy between any eligible projects in that organization,
including restricted projects. The key cannot list project images with
this grant alone.

Before automating a release, record the organization ID, source and destination
project IDs, source image ID and its home region ID from the dashboard or
from the corresponding project APIs with project credentials. Use a named,
ready Linux registry import or Dockerfile image in standard storage. Wait for
the source export to finish. Both projects must use standard retention.

The destination gets a new image ID. Standard storage charges apply. Files
and environment values embedded in the image travel with it. Changes or
deletions in either project never affect the other image.

## CLI

Set `DAYTONA_API_KEY` to the organization key. Generate and persist one UUID
as `COPY_KEY` for this release. If the response is lost, repeat this command
with the same inputs and UUID.

```sh
daytona org copy-image "$SOURCE_IMAGE_ID" --org "$ORG_ID" \
  --source-project "$SOURCE_PROJECT_ID" --destination-project "$DESTINATION_PROJECT_ID" \
  --region "$REGION_ID" --name release-42 --idempotency-key "$COPY_KEY" --wait --timeout 5m
```

Omit `--wait` to return on acceptance. Exit code 8 means the wait expired.
The copy continues. Exit code 1 for a failed copy means a new attempt needs
a new key and a free name. To reuse the name, have a destination operator
delete the failed image first.

## Python

With a v2 client configured with the same organization key, use the same UUID
to retry a submission. The async client exposes the same methods with `await`.

```python
location = dict(organization_id=org_id, destination_project_id=prod_id, region_id=region_id)

def submit():
    return client.images.create_copy(
        image_id, source_project_id=stage_id, name="release-42",
        idempotency_key=copy_key, **location,
    )

copy = submit()
assert submit().id == copy.id
result = client.images.get_copy(copy.id, wait="ready", timeout_ms=30000, **location)
```

## TypeScript

```ts
const location = { organizationId, destinationProjectId, regionId }
const copy = await client.images.createCopy(imageId, {
  ...location, sourceProjectId, name: 'release-42', idempotencyKey: copyKey,
})
const result = await client.images.getCopy(copy.id, { ...location, wait: 'ready', timeoutMs: 30000 })
```

## Go

```go
copy, err := client.Images().CreateCopy(ctx, imageID, daytona.CreateImageCopyOptions{
    OrganizationID: orgID, SourceProjectID: stageID, DestinationProjectID: prodID,
    RegionID: regionID, Name: "release-42", IdempotencyKey: copyKey,
})
if err != nil { return err }
timeout := 30 * time.Second
result, err := client.Images().GetCopy(ctx, copy.ID, daytona.GetImageCopyOptions{
    OrganizationID: orgID, DestinationProjectID: prodID, RegionID: regionID,
    Wait: "ready", Timeout: &timeout,
})
if err != nil { return err }
```

A single status call can still return `pending`. Repeat the read until your
deadline. Use the image once the status is `ready`. A `failed` result is
terminal. Retry keys are scoped to the organization and home region and
remain reserved for 24 hours after destination deletion.
