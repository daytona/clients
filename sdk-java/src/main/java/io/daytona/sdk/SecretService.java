// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.api.client.api.SecretApi;
import io.daytona.api.client.model.CreateSecret;
import io.daytona.api.client.model.UpdateSecret;
import io.daytona.sdk.model.CreateSecretParams;
import io.daytona.sdk.model.ListSecretsQuery;
import io.daytona.sdk.model.ListSecretsResponse;
import io.daytona.sdk.model.Secret;
import io.daytona.sdk.model.UpdateSecretParams;

import java.util.ArrayList;
import java.util.List;

/**
 * Service for managing organization-scoped Daytona Secrets.
 *
 * <p>Secrets can be created, listed, retrieved, updated, and deleted. Provision Secrets from a trusted
 * host or the dashboard, and keep Daytona client credentials on that host, not in the Sandbox.
 * Mount existing organization Secret names through the create-sandbox {@code secrets} field.
 * The plaintext {@code value} is write-only and is never returned by the API.
 * The Sandbox receives opaque placeholders, substituted only in HTTPS request headers to allowed hosts.
 * Send the literal placeholder. For HTTP Basic authentication, Base64-encode {@code username:password}
 * with the literal placeholder in either field, then send {@code Authorization: Basic <encoded credentials>}.
 * The proxy substitutes placeholders in the decoded credentials before forwarding the HTTPS request.
 *
 * <p>Secrets created with omitted or empty {@code hosts} permit any HTTPS destination. Set a narrow
 * list of exact provider hostnames for every Secret. Allowed hosts do not limit API actions or charges.
 *
 * <p>On connections the egress proxy terminates, placeholders remaining in the URL or query string,
 * or in headers for a host not allowed by the Secret, are refused with HTTP 502.
 * Plain HTTP placeholders are also refused: HTTP 502 through the explicit proxy, or a dropped
 * connection through the transparent proxy. Request bodies and WebSocket frames pass literal
 * placeholders unchanged. Substitution is unsupported for SSH, native database or raw TCP traffic,
 * local signing, or inbound verification.
 */
public class SecretService {
    private final SecretApi secretApi;

    SecretService(SecretApi secretApi) {
        this.secretApi = secretApi;
    }

    /**
     * Creates a new Secret.
     *
     * @param params creation parameters; {@code name} must match {@code ^[a-zA-Z_][a-zA-Z0-9_-]*$} and
     *               be unique within the organization
     * @return created {@link Secret} (without the plaintext {@code value})
     * @throws io.daytona.sdk.exception.DaytonaConflictException if a Secret with the same name already exists
     * @throws io.daytona.sdk.exception.DaytonaException if creation fails
     */
    public Secret create(CreateSecretParams params) {
        CreateSecret req = new CreateSecret().name(params.getName()).value(params.getValue());
        if (params.getDescription() != null) {
            req.setDescription(params.getDescription());
        }
        if (params.getHosts() != null) {
            req.setHosts(params.getHosts());
        }
        io.daytona.api.client.model.Secret secret = ExceptionMapper.callMain(
                () -> secretApi.createSecret(req, null)
        );
        return toSecret(secret);
    }

    /**
     * Lists Secrets in the organization one page at a time, using default query parameters.
     *
     * <pre>{@code
     * try (Daytona daytona = new Daytona()) {
     *     ListSecretsResponse page = daytona.secret().list();
     *     System.out.printf("Fetched %d of %d secrets%n", page.getItems().size(), page.getTotal());
     *     for (var secret : page.getItems()) {
     *         System.out.println(secret.getName() + " (" + secret.getId() + ")");
     *     }
     * }
     * }</pre>
     *
     * @return page of Secrets; {@code nextCursor} is {@code null} when there are no more pages
     * @throws io.daytona.sdk.exception.DaytonaException if the API request fails
     */
    public ListSecretsResponse list() {
        return list(null);
    }

    /**
     * Lists Secrets in the organization one page at a time. Pass the {@code nextCursor} from a
     * previous response as the query {@code cursor} to fetch the next page.
     *
     * <pre>{@code
     * try (Daytona daytona = new Daytona()) {
     *     ListSecretsQuery query = new ListSecretsQuery();
     *     query.setLimit(50);
     *
     *     while (true) {
     *         ListSecretsResponse page = daytona.secret().list(query);
     *         System.out.printf("Fetched %d of %d secrets%n", page.getItems().size(), page.getTotal());
     *         for (var secret : page.getItems()) {
     *             System.out.println(secret.getName() + " (" + secret.getId() + ")");
     *         }
     *         if (page.getNextCursor() == null) {
     *             break;
     *         }
     *         query.setCursor(page.getNextCursor());
     *     }
     * }
     * }</pre>
     *
     * @param query optional filter, sort, and pagination parameters; may be {@code null}
     * @return page of Secrets; {@code nextCursor} is {@code null} when there are no more pages
     * @throws io.daytona.sdk.exception.DaytonaException if the API request fails
     */
    public ListSecretsResponse list(ListSecretsQuery query) {
        String cursor = query == null ? null : query.getCursor();
        Integer limit = query == null ? null : query.getLimit();
        String name = query == null ? null : query.getName();
        String sort = query == null ? null : query.getSort();
        String order = query == null ? null : query.getOrder();
        io.daytona.api.client.model.ListSecretsResponse result = ExceptionMapper.callMain(
                () -> secretApi.listSecretsPaginated(null, cursor, limit, name, sort, order)
        );

        ListSecretsResponse output = new ListSecretsResponse();
        List<Secret> items = new ArrayList<Secret>();
        if (result != null && result.getItems() != null) {
            for (io.daytona.api.client.model.Secret secret : result.getItems()) {
                items.add(toSecret(secret));
            }
        }
        output.setItems(items);
        output.setTotal(result != null && result.getTotal() != null ? result.getTotal().intValue() : 0);
        output.setNextCursor(result == null ? null : result.getNextCursor());
        return output;
    }

    /**
     * Retrieves a Secret by ID.
     *
     * @param secretId Secret identifier
     * @return matching {@link Secret}
     * @throws io.daytona.sdk.exception.DaytonaNotFoundException if no Secret with the given ID exists
     * @throws io.daytona.sdk.exception.DaytonaException if the request fails
     */
    public Secret get(String secretId) {
        io.daytona.api.client.model.Secret secret = ExceptionMapper.callMain(() -> secretApi.getSecret(secretId, null));
        return toSecret(secret);
    }

    /**
     * Updates an existing Secret. Omitted ({@code null}) value, description, and hosts fields are left unchanged.
     *
     * <p>Set {@code params.hosts} to replace the allowed hosts with a narrow list of exact provider
     * hostnames. An explicit empty list removes host restrictions.
     *
     * @param secretId Secret identifier
     * @param params fields to update
     * @return updated {@link Secret}
     * @throws io.daytona.sdk.exception.DaytonaNotFoundException if no Secret with the given ID exists
     * @throws io.daytona.sdk.exception.DaytonaException if the request fails
     */
    public Secret update(String secretId, UpdateSecretParams params) {
        UpdateSecret req = new UpdateSecret();
        if (params.getValue() != null) {
            req.setValue(params.getValue());
        }
        if (params.getDescription() != null) {
            req.setDescription(params.getDescription());
        }
        req.setHosts(params.getHosts());
        io.daytona.api.client.model.Secret secret = ExceptionMapper.callMain(
                () -> secretApi.updateSecret(secretId, req, null)
        );
        return toSecret(secret);
    }

    /**
     * Deletes a Secret by ID.
     *
     * @param secretId Secret identifier
     * @throws io.daytona.sdk.exception.DaytonaNotFoundException if no Secret with the given ID exists
     * @throws io.daytona.sdk.exception.DaytonaException if deletion fails
     */
    public void delete(String secretId) {
        ExceptionMapper.runMain(() -> secretApi.deleteSecret(secretId, null));
    }

    private Secret toSecret(io.daytona.api.client.model.Secret source) {
        Secret secret = new Secret();
        if (source != null) {
            secret.setId(source.getId());
            secret.setName(source.getName());
            secret.setDescription(source.getDescription());
            secret.setPlaceholder(source.getPlaceholder());
            secret.setHosts(source.getHosts());
            secret.setCreatedAt(source.getCreatedAt() == null ? null : source.getCreatedAt().toString());
            secret.setUpdatedAt(source.getUpdatedAt() == null ? null : source.getUpdatedAt().toString());
        }
        return secret;
    }
}
