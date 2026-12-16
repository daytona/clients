// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona_test

import (
	"context"
	"log"

	daytona "go.daytona.com/sdk/v2"
)

func ExampleClient_CreateGPU() {
	client, err := daytona.New()
	if err != nil {
		log.Print(err)
		return
	}
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			log.Print(closeErr)
		}
	}()
	ctx := context.Background()
	// A whole DGX Spark, from an image imported from a registry.
	sandbox, err := client.CreateGPU(ctx, "img_abc", &daytona.CreateGPUOptions{
		GPUType: []daytona.GPUType{daytona.GPUTypeGB10},
	})
	if sandbox != nil {
		defer deleteSandbox(ctx, sandbox)
	}
	if err != nil {
		log.Print(err)
		return
	}
	result, err := sandbox.Exec(ctx, "nvidia-smi", nil)
	if err != nil {
		log.Print(err)
		return
	}
	log.Print(result.Stdout)
	// A read reports the class and the GPU type the sandbox was placed on.
	if refreshErr := sandbox.Refresh(ctx); refreshErr != nil {
		log.Print(refreshErr)
		return
	}
	log.Print(sandbox.Info().Class, " ", sandbox.Info().GPUType)
}
