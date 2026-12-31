/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { components } from "./api.js"

// Keep the API schema's `T | null` unions verbatim. Unlike the optional-field
// aliases in toolbox-types.ts, these responses preserve explicit null values.
type Schema<K extends keyof components["schemas"]> = components["schemas"][K]

export type AuditActionList = Schema<"AuditActionList">
export type AuditActionGroup = Schema<"AuditActionGroup">
export type BuildLogsUrl = Schema<"BuildLogsUrl">
export type BuildLogState = Schema<"BuildLogState">
export type BuildLogChunk = Schema<"BuildLogChunk">
export type BuildLogGap = Schema<"BuildLogGap">
export type BuildLogUnavailable = Schema<"BuildLogUnavailable">
export type BuildLogSourceChanged = Schema<"BuildLogSourceChanged">
export type BuildLogDone = Schema<"BuildLogDone">
export type BuildLogError = Schema<"BuildLogError">
export type SetSandboxPortRequest = Schema<"SetSandboxPortRequest">
export type DaytonaPreviewUrl = Schema<"PreviewUrl">
export type CreateImageRequest = Schema<"CreateImageRequest">
export type CreateSandboxProcessExitActionRequest = Schema<"CreateSandboxProcessExitActionRequest">
export type SandboxProcessExitAction = Schema<"SandboxProcessExitAction">
export type AsyncOperation = Schema<"AsyncOperation">
export type CreateImageResponse = AsyncOperation
export type CreateBuildContextUploadRequest = Schema<"CreateBuildContextUploadRequest">
export type CompleteBuildContextUploadRequest = Schema<"CompleteBuildContextUploadRequest">
export type BuildContextUpload = Schema<"BuildContextUpload">
export type BuildContextUploadPart = Schema<"BuildContextUploadPart">
type ReservationDefaults = 'auto_renew_when_empty' | 'periods'
type ReservationPurchase<T extends Schema<"CreateReservationRequest">> =
  Omit<T, ReservationDefaults> & Partial<Pick<T, ReservationDefaults>>
export type CreateReservationRequest = ReservationPurchase<Schema<"CreateReservationRequest">>
export type CreateReservationsBulkRequest = ReservationPurchase<Schema<"CreateReservationsBulkRequest">>
export type Region = Schema<"Region">
export type RegionList = Schema<"RegionList">
export type MacReservationBatch = Omit<Schema<"MacReservationBatch">, 'reservations'> & {
  reservations: MacReservation[]
}
export type CreateSnapshotRequest = Schema<"CreateSandboxSnapshotRequest">
export type CreateSnapshotResponse = AsyncOperation
export type CreateSandboxResponse = Schema<"SandboxCreateOperation">
export type ProjectApiKeyWithContext = Schema<"ProjectApiKeyWithContext">
export type ProjectBudget = Schema<"ProjectBudget">
export type OrganizationLimits = Schema<"OrganizationLimits">
export type EndpointListResponse = Omit<Schema<"SandboxPortPage">, 'ports'> & {
  ports: PreviewEndpoint[]
}
export type ForkRequest = Schema<"ForkSandboxRequest">
export type ForkResponse = Schema<"ForkSandboxOperation">
export type ImageBuild = Schema<"ImageBuild">
export type ImageBuildPage = Schema<"ImageBuildPage">
// The API will stop returning the regions of images and snapshots, so both
// fields are read as optional although the contract still requires them.
type RegionsOptional<T extends { region_id: string; region_ids: string[] }> =
  Omit<T, 'region_id' | 'region_ids'> & Partial<Pick<T, 'region_id' | 'region_ids'>>
export type ImageListItem = RegionsOptional<Schema<"ImageListItem">>
export type ImagePage = Omit<Schema<"ImagePage">, 'images'> & {
  images: ImageListItem[]
}
export type ImageSearchPage = Omit<Schema<"ImageSearchPage">, 'images'> & {
  images: ImageListItem[]
}
export type ListReservationsResponse = Schema<"ReservationPage">
export type MacReservationListItem = Schema<"MacReservationListItem">
export type ListSecretsResponse = Omit<Schema<"SecretPage">, 'secrets'> & {
  secrets: Secret[]
}
export type ListSnapshotsResponse = Omit<Schema<"SnapshotPage">, 'snapshots'> & {
  snapshots: Snapshot[]
}
export type SnapshotSearchPage = Omit<Schema<"SnapshotSearchPage">, 'snapshots'> & {
  snapshots: Snapshot[]
}
export type ListSandboxesResponse = Omit<Schema<"SandboxPage">, 'sandboxes'> & {
  sandboxes: SandboxListItem[]
}
export type MacCatalog = Schema<"MacCatalog">
export type MacModel = Schema<"MacModel">
export type MacModelList = Omit<Schema<"MacModelList">, 'mac_models'> & {
  mac_models: MacModel[]
}
export type MacReservation = Schema<"MacReservation">
export type MacReservationSoftware = Schema<"MacReservationSoftware">
export type PreviewEndpoint = Schema<"SandboxPort">
export type PutSecretRequest = Schema<"SetSecretRequest">
export type Registry = Schema<"Registry">
export type RegistryPage = Schema<"RegistryPage">
export type SetRegistryRequest = Schema<"SetRegistryRequest">
export type Secret = Schema<"Secret">
export type SignFileUrlRequest = Schema<"SignSandboxFileUrlRequest">
export type SignedFileUrlResponse = Schema<"SignedFileUrl">
export type SignedPreviewUrlResponse = Schema<"SignedPreviewUrl">
export type Snapshot = RegionsOptional<Schema<"Snapshot">>
export type UpdateReservationRequest = Schema<"UpdateReservationRequest">
export type CreateReservationRenewalRequest = Schema<"CreateReservationRenewalRequest">
export type Sandbox = Schema<"Sandbox">
export type DesktopSettings = Schema<"DesktopSettings">
export type SandboxListItem = Schema<"SandboxListItem">
export type CreateImageCaptureRequest = Schema<"CreateSandboxImageRequest">
export type CreateSandboxRequest = Schema<"CreateSandboxRequest">
export type CreateSandboxFromSnapshotRequest = Schema<"CreateSandboxFromSnapshotRequest">
export type CreateMacosSandboxRequest = Schema<"CreateMacosSandboxRequest">
export type CreateGpuSandboxRequest = Schema<"CreateGpuSandboxRequest">
export type CreateWindowsSandboxRequest = Schema<"CreateWindowsSandboxRequest">
export type PromoteImageRequest = Schema<"UpdateImageRequest">
export type ImageReference = Schema<"ImageReference">
export type SnapshotReference = Schema<"SnapshotReference">
export type CreateVolumeRequest = Schema<"CreateVolumeRequest">
export type BucketOptions = Schema<"BucketOptions">
export type ListVolumesResponse = Schema<"VolumePage">
export type Volume = Schema<"Volume">
