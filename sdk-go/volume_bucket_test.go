// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// The bucket rules are shared with the Python SDK's
// tests/test_registries_and_bucket_volumes.py and the TypeScript SDK's
// tests/registries-and-bucket-volumes.test.ts.

func TestVolumesCreate_whenBucketOptionsAreGiven(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts *CreateVolumeOptions
		body string
	}{
		{
			"secret names, type inferred",
			&CreateVolumeOptions{Bucket: &BucketOptions{Name: "corp-data", AccessKeySecret: "AWS_KEY", SecretKeySecret: "AWS_SECRET"}},
			`{"name":"data","type":"bucket","bucket":{"name":"corp-data",` +
				`"credentials":{"access_key_secret":"AWS_KEY","secret_key_secret":"AWS_SECRET"}}}`,
		},
		{
			"role ARN, every field",
			&CreateVolumeOptions{Type: VolumeTypeBucket, Bucket: &BucketOptions{
				Name: "corp-data", Endpoint: "https://s3.example.com", Region: "eu-west-1", Prefix: "team/",
				PathStyle: true, RoleARN: "arn:aws:iam::123456789012:role/daytona-bucket",
			}},
			`{"name":"data","type":"bucket","bucket":{"name":"corp-data","endpoint":"https://s3.example.com",` +
				`"region":"eu-west-1","prefix":"team/","path_style":true,` +
				`"credentials":{"role_arn":"arn:aws:iam::123456789012:role/daytona-bucket"}}}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fixture := volumeFixture()
			fixture["type"] = "bucket"
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /volumes": jsonHandler(t, fixture)})
			client := newTestClient(t, fake.Server)
			// When
			got, err := client.Volumes().Create(t.Context(), "data", tt.opts)
			// Then
			require.NoError(t, err)
			require.Equal(t, VolumeTypeBucket, got.Type)
			requests := fake.requests()
			require.Len(t, requests, 1)
			require.JSONEq(t, tt.body, string(requests[0].Body))
		})
	}
}

func TestVolumesCreate_whenBucketOptionsAreInvalid(t *testing.T) {
	const both = "Bucket.RoleARN replaces Bucket.AccessKeySecret and Bucket.SecretKeySecret; give one or the other"
	for _, tt := range []struct {
		name    string
		opts    CreateVolumeOptions
		message string
	}{
		{"role and both secrets", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", RoleARN: "arn", AccessKeySecret: "A", SecretKeySecret: "S"}}, both},
		{"role and one secret", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", RoleARN: "arn", SecretKeySecret: "S"}}, both},
		{"no credentials", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b"}}, "Bucket needs AccessKeySecret and SecretKeySecret (project secret names), or RoleARN"},
		{"one secret", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", AccessKeySecret: "A"}}, "Bucket.AccessKeySecret and Bucket.SecretKeySecret are required together"},
		{"blank role", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", RoleARN: " "}}, "Bucket.RoleARN must be a non-empty string"},
		{"blank name", CreateVolumeOptions{Bucket: &BucketOptions{Name: " ", RoleARN: "arn"}}, "Bucket.Name must be a non-empty string"},
		{"invalid UTF-8", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", RoleARN: "arn", Region: "\xff"}}, "Bucket.Region must be a UTF-8 string"},
		{"disk type", CreateVolumeOptions{Type: VolumeTypeDisk, Bucket: &BucketOptions{Name: "b", RoleARN: "arn"}}, "Bucket options need Type bucket"},
		{"size", CreateVolumeOptions{SizeGiB: 10, Bucket: &BucketOptions{Name: "b", RoleARN: "arn"}}, "SizeGiB applies to disk volumes only; a bucket volume has no size"},
		{"managed bucket size", CreateVolumeOptions{Type: VolumeTypeBucket, SizeGiB: 10}, "SizeGiB applies to disk volumes only; a bucket volume has no size"},
		{"blank access key secret", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", AccessKeySecret: " ", SecretKeySecret: "S"}}, "Bucket.AccessKeySecret must be a non-empty string"},
		{"role and blank secret key secret", CreateVolumeOptions{Bucket: &BucketOptions{Name: "b", RoleARN: "arn", SecretKeySecret: " "}}, "Bucket.SecretKeySecret must be a non-empty string"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /volumes": jsonHandler(t, volumeFixture())})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Volumes().Create(t.Context(), "data", &tt.opts)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, tt.message, sdkErr.Message)
			require.Equal(t, "SDK", sdkErr.Source)
			require.Empty(t, fake.requests())
		})
	}
}
