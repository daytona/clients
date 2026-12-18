// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import com.fasterxml.jackson.databind.ObjectMapper;
import io.daytona.api.client.api.SecretApi;
import io.daytona.api.client.model.CreateSecret;
import io.daytona.sdk.exception.DaytonaConflictException;
import io.daytona.sdk.exception.DaytonaNotFoundException;
import io.daytona.sdk.exception.DaytonaServerException;
import io.daytona.sdk.model.CreateSecretParams;
import io.daytona.sdk.model.ListSecretsQuery;
import io.daytona.sdk.model.ListSecretsResponse;
import io.daytona.sdk.model.Secret;
import io.daytona.sdk.model.UpdateSecretParams;
import okhttp3.mockwebserver.MockResponse;
import okhttp3.mockwebserver.MockWebServer;
import okhttp3.mockwebserver.RecordedRequest;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.extension.ExtendWith;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;
import org.mockito.ArgumentCaptor;
import org.mockito.Mock;
import org.mockito.junit.jupiter.MockitoExtension;

import java.time.OffsetDateTime;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.TimeUnit;
import java.util.stream.Stream;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.isNull;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

@ExtendWith(MockitoExtension.class)
class SecretServiceTest {

    @Mock
    private SecretApi secretApi;

    private SecretService service;

    @BeforeEach
    void setUp() {
        service = new SecretService(secretApi);
    }

    @Test
    void createMapsResponse() {
        when(secretApi.createSecret(any(), isNull())).thenReturn(
                secret("sec-1", "anthropic-prod", "dtn_secret_sec-1", Arrays.asList("api.anthropic.com")));

        CreateSecretParams params = new CreateSecretParams();
        params.setName("anthropic-prod");
        params.setValue("sk-ant-123");
        params.setDescription("prod key");
        params.setHosts(Arrays.asList("api.anthropic.com"));

        Secret result = service.create(params);

        assertThat(result.getId()).isEqualTo("sec-1");
        assertThat(result.getName()).isEqualTo("anthropic-prod");
        assertThat(result.getPlaceholder()).isEqualTo("dtn_secret_sec-1");
        assertThat(result.getHosts()).containsExactly("api.anthropic.com");
    }

    @Test
    void createBuildsRequest() {
        when(secretApi.createSecret(any(), isNull())).thenReturn(
                secret("sec-1", "anthropic-prod", "dtn_secret_sec-1", Collections.<String>emptyList()));

        CreateSecretParams params = new CreateSecretParams();
        params.setName("anthropic-prod");
        params.setValue("sk-ant-123");
        params.setDescription("prod key");
        params.setHosts(Arrays.asList("api.anthropic.com", "*.anthropic.com"));

        service.create(params);

        ArgumentCaptor<CreateSecret> captor = ArgumentCaptor.forClass(CreateSecret.class);
        verify(secretApi).createSecret(captor.capture(), isNull());
        CreateSecret req = captor.getValue();
        assertThat(req.getName()).isEqualTo("anthropic-prod");
        assertThat(req.getValue()).isEqualTo("sk-ant-123");
        assertThat(req.getDescription()).isEqualTo("prod key");
        assertThat(req.getHosts()).containsExactly("api.anthropic.com", "*.anthropic.com");
    }

    @Test
    void createOmitsUnsetOptionalFields() {
        when(secretApi.createSecret(any(), isNull())).thenReturn(
                secret("sec-1", "token", "dtn_secret_sec-1", null));

        CreateSecretParams params = new CreateSecretParams();
        params.setName("token");
        params.setValue("value");

        service.create(params);

        ArgumentCaptor<CreateSecret> captor = ArgumentCaptor.forClass(CreateSecret.class);
        verify(secretApi).createSecret(captor.capture(), isNull());
        CreateSecret req = captor.getValue();
        assertThat(req.getDescription()).isNull();
        assertThat(req.getHosts()).isEmpty();
    }

    @Test
    void createReturnsEmptyModelWhenApiReturnsNull() {
        when(secretApi.createSecret(any(), isNull())).thenReturn(null);

        CreateSecretParams params = new CreateSecretParams();
        params.setName("token");
        params.setValue("value");

        Secret result = service.create(params);

        assertThat(result.getId()).isNull();
        assertThat(result.getName()).isNull();
        assertThat(result.getPlaceholder()).isNull();
    }

    @Test
    void listPassesQueryParamsThrough() {
        when(secretApi.listSecretsPaginated(isNull(), any(), any(), any(), any(), any()))
                .thenReturn(paginatedResponse(Collections.<io.daytona.api.client.model.Secret>emptyList(), 0, null));

        ListSecretsQuery query = new ListSecretsQuery();
        query.setCursor("cursor-1");
        query.setLimit(50);
        query.setName("anthropic");
        query.setSort("name");
        query.setOrder("asc");

        service.list(query);

        verify(secretApi).listSecretsPaginated(isNull(), org.mockito.ArgumentMatchers.eq("cursor-1"),
                org.mockito.ArgumentMatchers.eq(50), org.mockito.ArgumentMatchers.eq("anthropic"),
                org.mockito.ArgumentMatchers.eq("name"), org.mockito.ArgumentMatchers.eq("asc"));
    }

    @Test
    void listPassesNullsWhenQueryOmitted() {
        when(secretApi.listSecretsPaginated(isNull(), isNull(), isNull(), isNull(), isNull(), isNull()))
                .thenReturn(paginatedResponse(Collections.<io.daytona.api.client.model.Secret>emptyList(), 0, null));

        service.list();

        verify(secretApi).listSecretsPaginated(isNull(), isNull(), isNull(), isNull(), isNull(), isNull());
    }

    @Test
    void listMapsResponse() {
        when(secretApi.listSecretsPaginated(isNull(), isNull(), isNull(), isNull(), isNull(), isNull()))
                .thenReturn(paginatedResponse(Arrays.asList(
                        secret("sec-1", "anthropic-prod", "dtn_secret_sec-1", Arrays.asList("api.anthropic.com")),
                        secret("sec-2", "openai-prod", "dtn_secret_sec-2", Arrays.asList("api.openai.com"))
                ), 42, "cursor-next"));

        ListSecretsResponse result = service.list();

        assertThat(result.getItems())
                .extracting(Secret::getName)
                .containsExactly("anthropic-prod", "openai-prod");
        assertThat(result.getTotal()).isEqualTo(42);
        assertThat(result.getNextCursor()).isEqualTo("cursor-next");
    }

    @Test
    void listPreservesNullNextCursor() {
        when(secretApi.listSecretsPaginated(isNull(), isNull(), isNull(), isNull(), isNull(), isNull()))
                .thenReturn(paginatedResponse(Arrays.asList(
                        secret("sec-1", "anthropic-prod", "dtn_secret_sec-1", Arrays.asList("api.anthropic.com"))
                ), 1, null));

        ListSecretsResponse result = service.list();

        assertThat(result.getNextCursor()).isNull();
    }

    @Test
    void listReturnsEmptyPageWhenApiReturnsNull() {
        when(secretApi.listSecretsPaginated(isNull(), isNull(), isNull(), isNull(), isNull(), isNull()))
                .thenReturn(null);

        ListSecretsResponse result = service.list();

        assertThat(result.getItems()).isEmpty();
        assertThat(result.getTotal()).isZero();
        assertThat(result.getNextCursor()).isNull();
    }

    @Test
    void getMapsResponse() {
        when(secretApi.getSecret("sec-1", null)).thenReturn(
                secret("sec-1", "anthropic-prod", "dtn_secret_sec-1", Arrays.asList("api.anthropic.com")));

        Secret result = service.get("sec-1");

        assertThat(result.getId()).isEqualTo("sec-1");
        assertThat(result.getName()).isEqualTo("anthropic-prod");
        assertThat(result.getHosts()).containsExactly("api.anthropic.com");
    }

    @Test
    void getReturnsEmptyModelWhenApiReturnsNull() {
        when(secretApi.getSecret("sec-1", null)).thenReturn(null);

        Secret result = service.get("sec-1");

        assertThat(result.getId()).isNull();
        assertThat(result.getName()).isNull();
        assertThat(result.getPlaceholder()).isNull();
    }

    @ParameterizedTest(name = "{0}")
    @MethodSource("updateRequests")
    void updateSendsHostsOmissionAndRestrictionsOverHttp(
            String scenario, String value, String description, List<String> hosts,
            String expectedBody, List<String> responseHosts) throws Exception {
        ObjectMapper mapper = new ObjectMapper();
        try (MockWebServer server = new MockWebServer()) {
            server.enqueue(new MockResponse()
                    .setHeader("Content-Type", "application/json")
                    .setBody("{\"id\":\"sec-1\",\"name\":\"anthropic-prod\","
                            + "\"placeholder\":\"dtn_secret_sec-1\","
                            + "\"hosts\":" + mapper.writeValueAsString(responseHosts) + ","
                            + "\"createdAt\":\"2026-06-25T00:00:00Z\","
                            + "\"updatedAt\":\"2026-06-25T00:00:00Z\"}"));

            try (Daytona daytona = new Daytona(new DaytonaConfig.Builder()
                    .apiKey("test-key")
                    .apiUrl(server.url("/").toString())
                    .build())) {
                UpdateSecretParams params = new UpdateSecretParams();
                params.setValue(value);
                params.setDescription(description);
                params.setHosts(hosts);

                Secret result = daytona.secret().update("sec-1", params);

                RecordedRequest request = server.takeRequest(5, TimeUnit.SECONDS);
                assertThat(request).isNotNull();
                assertThat(request.getMethod()).isEqualTo("PATCH");
                assertThat(request.getPath()).isEqualTo("/secret/sec-1");
                assertThat(mapper.readTree(request.getBody().readUtf8()))
                        .isEqualTo(mapper.readTree(expectedBody));
                assertThat(result.getHosts()).containsExactlyElementsOf(responseHosts);
            }
        }
    }

    private static Stream<Arguments> updateRequests() {
        return Stream.of(
                Arguments.of("value-only update omits hosts", "sk-ant-new", null, null,
                        "{\"value\":\"sk-ant-new\"}", Collections.singletonList("api.anthropic.com")),
                Arguments.of("description-only update omits hosts", null, "rotated key", null,
                        "{\"description\":\"rotated key\"}", Collections.singletonList("api.anthropic.com")),
                Arguments.of("empty hosts removes restrictions", null, null, Collections.<String>emptyList(),
                        "{\"hosts\":[]}", Collections.<String>emptyList()),
                Arguments.of("exact hosts replaces restrictions", "sk-ant-new", "rotated key",
                        Arrays.asList("api.anthropic.com", "api.openai.com"),
                        "{\"value\":\"sk-ant-new\",\"description\":\"rotated key\","
                                + "\"hosts\":[\"api.anthropic.com\",\"api.openai.com\"]}",
                        Arrays.asList("api.anthropic.com", "api.openai.com"))
        );
    }

    @Test
    void deleteDelegatesToApi() {
        service.delete("sec-1");

        verify(secretApi).deleteSecret("sec-1", null);
    }

    @Test
    void createMapsConflictError() {
        when(secretApi.createSecret(any(), isNull()))
                .thenThrow(new io.daytona.api.client.ApiException(409, "conflict", null, "{\"message\":\"name exists\"}"));

        CreateSecretParams params = new CreateSecretParams();
        params.setName("anthropic-prod");
        params.setValue("value");

        assertThatThrownBy(() -> service.create(params))
                .isInstanceOf(DaytonaConflictException.class)
                .hasMessage("name exists");
    }

    @ParameterizedTest
    @MethodSource("mappedMainApiExceptions")
    void getMapsApiErrors(int status, Class<? extends RuntimeException> type) {
        when(secretApi.getSecret("sec-1", null))
                .thenThrow(new io.daytona.api.client.ApiException(status, "boom", null, "{\"message\":\"mapped\"}"));

        assertThatThrownBy(() -> service.get("sec-1"))
                .isInstanceOf(type)
                .hasMessage("mapped");
    }

    private static Stream<Arguments> mappedMainApiExceptions() {
        return Stream.of(
                Arguments.of(404, DaytonaNotFoundException.class),
                Arguments.of(500, DaytonaServerException.class)
        );
    }

    private static io.daytona.api.client.model.ListSecretsResponse paginatedResponse(
            java.util.List<io.daytona.api.client.model.Secret> items, int total, String nextCursor) {
        io.daytona.api.client.model.ListSecretsResponse response = new io.daytona.api.client.model.ListSecretsResponse();
        response.setItems(items);
        response.setTotal(total);
        response.setNextCursor(nextCursor);
        return response;
    }

    private static io.daytona.api.client.model.Secret secret(String id, String name, String placeholder, java.util.List<String> hosts) {
        io.daytona.api.client.model.Secret secret = new io.daytona.api.client.model.Secret();
        secret.setId(id);
        secret.setName(name);
        secret.setPlaceholder(placeholder);
        if (hosts != null) {
            secret.setHosts(hosts);
        }
        secret.setCreatedAt(OffsetDateTime.parse("2026-06-25T00:00:00Z"));
        secret.setUpdatedAt(OffsetDateTime.parse("2026-06-25T00:00:00Z"));
        return secret;
    }
}
