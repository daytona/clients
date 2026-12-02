// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona_test

import (
	"context"
	"log"
	"os"

	daytona "go.daytona.com/sdk/v2"
)

func ExampleRegistries_Set() {
	client, err := daytona.New()
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			log.Print(closeErr)
		}
	}()

	ctx := context.Background()
	registry, err := client.Registries().Set(ctx, "ghcr.io", &daytona.SetRegistryOptions{
		Username: "octo",
		Password: os.Getenv("GHCR_TOKEN"),
		Kind:     daytona.RegistryKindGHCR,
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(registry.Host, registry.Kind, registry.Username) // Never contains the password.
}

func ExampleVolumes_Create_bucket() {
	client, err := daytona.New()
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			log.Print(closeErr)
		}
	}()

	volume, err := client.Volumes().Create(context.Background(), "corp-data", &daytona.CreateVolumeOptions{
		Bucket: &daytona.BucketOptions{
			Name:    "corp-data",
			Region:  "eu-west-1",
			RoleARN: "arn:aws:iam::123456789012:role/daytona-bucket",
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(volume.ID, volume.Type)
	if deleteErr := client.Volumes().Delete(context.Background(), volume.ID, &daytona.DeleteVolumeOptions{IDOnly: true}); deleteErr != nil {
		log.Print(deleteErr)
	}
}
