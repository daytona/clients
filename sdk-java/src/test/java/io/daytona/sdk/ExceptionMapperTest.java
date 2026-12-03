// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.sdk.exception.DaytonaAuthenticationException;
import io.daytona.sdk.exception.DaytonaBadRequestException;
import io.daytona.sdk.exception.DaytonaConflictException;
import io.daytona.sdk.exception.DaytonaConnectionException;
import io.daytona.sdk.exception.DaytonaException;
import io.daytona.sdk.exception.DaytonaFileReadFailedException;
import io.daytona.sdk.exception.DaytonaInvalidFilePathException;
import io.daytona.sdk.exception.DaytonaForbiddenException;
import io.daytona.sdk.exception.DaytonaNotFoundException;
import io.daytona.sdk.exception.DaytonaRateLimitException;
import io.daytona.sdk.exception.DaytonaServerException;
import io.daytona.sdk.exception.DaytonaTimeoutException;
import io.daytona.sdk.exception.DaytonaUnprocessableEntityException;
import org.junit.jupiter.api.Test;

import java.io.IOException;
import java.net.ConnectException;
import java.net.SocketTimeoutException;
import java.util.LinkedHashMap;
import java.util.Map;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;

class ExceptionMapperTest {

    @Test
    void callMainMapsBadRequest() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(400, "bad", null, "{\"message\":\"invalid\"}");
        })).isInstanceOf(DaytonaBadRequestException.class).hasMessage("invalid");
    }

    @Test
    void callMainMapsAuthentication() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(401, "auth", null, "{\"message\":\"denied\"}");
        })).isInstanceOf(DaytonaAuthenticationException.class).hasMessage("denied");
    }

    @Test
    void callAnalyticsMapsStatusMessageAndHeaders() {
        assertThatThrownBy(() -> ExceptionMapper.callAnalytics(() -> {
            throw new io.daytona.analytics.api.client.ApiException(404, "missing", null,
                    "{\"message\":\"Sandbox not found\"}");
        })).isInstanceOf(DaytonaNotFoundException.class).hasMessage("Sandbox not found");

        assertThatThrownBy(() -> ExceptionMapper.callAnalytics(() -> {
            throw new io.daytona.analytics.api.client.ApiException(429, "limit",
                    Map.of("Retry-After", java.util.List.of("10")),
                    "{\"message\":\"Daytona API rate limit exceeded\"}");
        })).isInstanceOfSatisfying(DaytonaRateLimitException.class, e -> {
            assertThat(e).hasMessage("Daytona API rate limit exceeded");
            assertThat(e.getHeaders()).containsEntry("Retry-After", "10");
        });

        assertThatThrownBy(() -> ExceptionMapper.callAnalytics(() -> {
            throw new io.daytona.analytics.api.client.ApiException(401, "auth", null,
                    "{\"message\":\"Unauthorized\"}");
        })).isInstanceOf(DaytonaAuthenticationException.class).hasMessage("Unauthorized");
    }

    @Test
    void callToolboxMapsForbiddenAndNotFound() {
        assertThatThrownBy(() -> ExceptionMapper.callToolbox(() -> {
            throw new io.daytona.toolbox.client.ApiException(403, "forbidden", null, "{\"error\":\"blocked\"}");
        })).isInstanceOf(DaytonaForbiddenException.class).hasMessage("blocked");

        assertThatThrownBy(() -> ExceptionMapper.callToolbox(() -> {
            throw new io.daytona.toolbox.client.ApiException(404, "missing", null, "{\"message\":\"gone\"}");
        })).isInstanceOf(DaytonaNotFoundException.class).hasMessage("gone");
    }

    @Test
    void mapsConflictValidationAndRateLimit() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(409, "conflict", null, "{\"message\":\"exists\"}");
        })).isInstanceOf(DaytonaConflictException.class).hasMessage("exists");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(422, "invalid", null, "{\"message\":\"bad data\"}");
        })).isInstanceOf(DaytonaUnprocessableEntityException.class)
                .isInstanceOf(io.daytona.sdk.exception.DaytonaValidationException.class)
                .hasMessage("bad data");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(429, "limit", null, "{\"message\":\"too many\"}");
        })).isInstanceOf(DaytonaRateLimitException.class).hasMessage("too many");
    }

    @Test
    void mapsServerAndGenericStatuses() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(503, "server", null, "{\"message\":\"retry\"}");
        })).isInstanceOf(DaytonaServerException.class).hasMessage("retry");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(418, "teapot", null, "raw body");
        })).isInstanceOf(DaytonaException.class).satisfies(error -> {
            DaytonaException exception = (DaytonaException) error;
            assertThat(exception.getStatusCode()).isEqualTo(418);
            assertThat(exception.getMessage()).isEqualTo("raw body");
        });
    }

    @Test
    void usesFallbackMessageWhenBodyMissing() {
        assertThatThrownBy(() -> ExceptionMapper.callToolbox(() -> {
            throw new io.daytona.toolbox.client.ApiException(500, "server", null, null);
        })).isInstanceOf(DaytonaServerException.class).hasMessage("Request failed with status 500");
    }

    @Test
    void extractsErrorFieldAndRawBodyWhenMessageMissing() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(404, "missing", null, "{\"error\":\"gone\"}");
        })).isInstanceOf(DaytonaNotFoundException.class).hasMessage("gone");

        assertThatThrownBy(() -> ExceptionMapper.callToolbox(() -> {
            throw new io.daytona.toolbox.client.ApiException(418, "teapot", null, "not-json");
        })).isInstanceOf(DaytonaException.class).hasMessage("not-json");
    }

    @Test
    void preservesEscapedJsonMessageContent() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(400, "bad", null, "{\"message\":\"invalid \\\"value\\\"\"}");
        })).isInstanceOf(DaytonaBadRequestException.class).hasMessage("invalid \\\"value\\\"");
    }

    @Test
    void runHelpersMapApiExceptions() {
        assertThatThrownBy(() -> ExceptionMapper.runMain(() -> {
            throw new io.daytona.api.client.ApiException(409, "conflict", null, "{\"message\":\"exists\"}");
        })).isInstanceOf(DaytonaConflictException.class).hasMessage("exists");

        assertThatThrownBy(() -> ExceptionMapper.runToolbox(() -> {
            throw new io.daytona.toolbox.client.ApiException(403, "forbidden", null, "{\"message\":\"blocked\"}");
        })).isInstanceOf(DaytonaForbiddenException.class).hasMessage("blocked");
    }

    @Test
    void runHelpersExecuteSuccessfulCallbacks() {
        String value = ExceptionMapper.callMain(() -> "ok");
        ExceptionMapper.runMain(() -> { });
        ExceptionMapper.runToolbox(() -> { });

        assertThat(value).isEqualTo("ok");
    }

    @Test
    void preservesApiExceptionAsCause() {
        io.daytona.api.client.ApiException apiException =
                new io.daytona.api.client.ApiException(404, "not found", null, "{\"message\":\"gone\"}");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .isInstanceOf(DaytonaNotFoundException.class)
                .hasCause(apiException);
    }

    @Test
    void preservesNestedIoExceptionCauseChain() {
        IOException ioException = new IOException("connection reset");
        io.daytona.api.client.ApiException apiException = new io.daytona.api.client.ApiException(ioException);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .hasCause(apiException)
                .hasRootCause(ioException);
    }

    @Test
    void mapsSocketTimeoutToTimeoutException() {
        SocketTimeoutException timeout = new SocketTimeoutException("Read timed out");
        io.daytona.api.client.ApiException apiException = new io.daytona.api.client.ApiException(timeout);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .isInstanceOf(DaytonaTimeoutException.class)
                .hasMessageContaining("Read timed out")
                .hasCause(apiException);
    }

    @Test
    void preservesMappedStatusAndHeaders() {
        Map<String, String> headers = new LinkedHashMap<String, String>();
        headers.put("Retry-After", "30");

        DaytonaException exception = ExceptionMapper.map(
                504,
                "{\"message\":\"gateway timeout\",\"error_code\":\"PROCESS_EXECUTION_TIMEOUT\",\"source\":\"DAYTONA_DAEMON\"}",
                headers,
                new RuntimeException("boom"));

        assertThat(exception).isInstanceOf(DaytonaTimeoutException.class);
        assertThat(exception.getStatusCode()).isEqualTo(504);
        assertThat(exception.getHeaders()).containsEntry("Retry-After", "30");

        headers.put("Retry-After", "999");
        assertThat(exception.getHeaders()).containsEntry("Retry-After", "30");
    }

    @Test
    void mapsDaemonFilesystemCodesThroughPublicMapper() {
        DaytonaException invalidFilePath = ExceptionMapper.map(
                400,
                "{" +
                        "\"message\":\"invalid file path: path points to a directory: /tmp\"," +
                        "\"code\":\"INVALID_FILE_PATH\"," +
                        "\"source\":\"DAYTONA_DAEMON\"" +
                        "}",
                new RuntimeException("boom"));

        assertThat(invalidFilePath)
                .isInstanceOf(DaytonaInvalidFilePathException.class)
                .isInstanceOf(DaytonaBadRequestException.class);

        DaytonaException fileReadFailed = ExceptionMapper.map(
                500,
                "{" +
                        "\"message\":\"failed to open file: /tmp/bad\\u0000path: invalid argument\"," +
                        "\"code\":\"FILE_READ_FAILED\"," +
                        "\"source\":\"DAYTONA_DAEMON\"" +
                        "}",
                new RuntimeException("boom"));

        assertThat(fileReadFailed)
                .isInstanceOf(DaytonaFileReadFailedException.class)
                .isInstanceOf(io.daytona.sdk.exception.DaytonaInternalServerException.class);
    }

    @Test
    void mapsConnectExceptionToConnectionException() {
        ConnectException connectException = new ConnectException("Connection refused");
        io.daytona.api.client.ApiException apiException = new io.daytona.api.client.ApiException(connectException);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .isInstanceOf(DaytonaConnectionException.class)
                .hasMessageContaining("Connection refused")
                .hasCause(apiException);
    }

    @Test
    void mapsGenericIoExceptionToConnectionException() {
        IOException ioException = new IOException("DNS resolution failed");
        io.daytona.api.client.ApiException apiException = new io.daytona.api.client.ApiException(ioException);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .isInstanceOf(DaytonaConnectionException.class)
                .hasMessageContaining("DNS resolution failed")
                .hasCause(apiException);
    }

    @Test
    void nullCauseDoesNotThrow() {
        DaytonaException exception = ExceptionMapper.map(400, "{\"message\":\"bad\"}", null);
        assertThat(exception).isInstanceOf(DaytonaBadRequestException.class);
        assertThat(exception.getCause()).isNull();
        assertThat(exception.getMessage()).isEqualTo("bad");
    }

    @Test
    void clientSideValidationApiExceptionIsNotMisclassifiedAsTransportFailure() {
        io.daytona.api.client.ApiException apiException = new io.daytona.api.client.ApiException(
                "Missing the required parameter 'id' when calling getSandbox(Async)");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> { throw apiException; }))
                .isInstanceOf(DaytonaException.class)
                .isNotInstanceOf(DaytonaConnectionException.class)
                .isNotInstanceOf(DaytonaTimeoutException.class)
                .hasMessageContaining("Missing the required parameter 'id'")
                .hasCause(apiException);
    }

    @Test
    void mapsNewHttpStatusClasses() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(410, "gone", null, "{\"message\":\"resource removed\"}");
        })).isInstanceOf(io.daytona.sdk.exception.DaytonaGoneException.class).hasMessage("resource removed");

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(500, "boom", null, "{\"message\":\"internal\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaInternalServerException.class)
                .isInstanceOf(DaytonaServerException.class);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(502, "gw", null, "{\"message\":\"bad gateway\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaBadGatewayException.class)
                .isInstanceOf(DaytonaServerException.class);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(503, "down", null, "{\"message\":\"unavailable\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaServiceUnavailableException.class)
                .isInstanceOf(DaytonaServerException.class);

        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(408, "slow", null, "{\"message\":\"timeout\"}");
        })).isInstanceOf(DaytonaTimeoutException.class).hasMessage("timeout");
    }

    @Test
    void domainCodeOverridesStatusCode() {
        // A 404 with a daemon GIT_REPO_NOT_FOUND code should map to the domain class.
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(
                    404, "not found", null,
                    "{\"message\":\"repo missing\",\"code\":\"GIT_REPO_NOT_FOUND\",\"source\":\"DAYTONA_DAEMON\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaGitRepoNotFoundException.class)
                .isInstanceOf(io.daytona.sdk.exception.DaytonaNotFoundException.class)
                .hasMessage("repo missing")
                .satisfies(error -> {
                    DaytonaException exception = (DaytonaException) error;
                    assertThat(exception.getStatusCode()).isEqualTo(404);
                    assertThat(exception.getCode()).isEqualTo("GIT_REPO_NOT_FOUND");
                    assertThat(exception.getSource()).isEqualTo("DAYTONA_DAEMON");
                });
    }

    @Test
    void gitTransportFailedMapsToDomainClass() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(
                    502, "bad gateway", null,
                    "{\"message\":\"dial tcp: lookup nonexistent.invalid: no such host\",\"code\":\"GIT_TRANSPORT_FAILED\",\"source\":\"DAYTONA_DAEMON\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaGitTransportFailedException.class)
                .isInstanceOf(io.daytona.sdk.exception.DaytonaBadGatewayException.class)
                .satisfies(error -> {
                    DaytonaException exception = (DaytonaException) error;
                    assertThat(exception.getCode()).isEqualTo("GIT_TRANSPORT_FAILED");
                    assertThat(exception.getSource()).isEqualTo("DAYTONA_DAEMON");
                });
    }

    @Test
    void gitRemoteRejectedMapsToDomainClass() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(
                    422, "unprocessable", null,
                    "{\"message\":\"command error on refs/heads/main: pre-receive hook declined\",\"code\":\"GIT_REMOTE_REJECTED\",\"source\":\"DAYTONA_DAEMON\"}");
        }))
                .isInstanceOf(io.daytona.sdk.exception.DaytonaGitRemoteRejectedException.class)
                .isInstanceOf(io.daytona.sdk.exception.DaytonaUnprocessableEntityException.class)
                .satisfies(error -> {
                    DaytonaException exception = (DaytonaException) error;
                    assertThat(exception.getCode()).isEqualTo("GIT_REMOTE_REJECTED");
                    assertThat(exception.getSource()).isEqualTo("DAYTONA_DAEMON");
                });
    }

    @Test
    void unknownCodeFallsBackToStatusClass() {
        assertThatThrownBy(() -> ExceptionMapper.callMain(() -> {
            throw new io.daytona.api.client.ApiException(
                    404, "missing", null,
                    "{\"message\":\"thing not found\",\"code\":\"SOMETHING_UNKNOWN\",\"source\":\"DAYTONA_API\"}");
        }))
                .isInstanceOf(DaytonaNotFoundException.class)
                .satisfies(error -> {
                    DaytonaException exception = (DaytonaException) error;
                    assertThat(exception.getCode()).isEqualTo("SOMETHING_UNKNOWN");
                    assertThat(exception.getSource()).isEqualTo("DAYTONA_API");
                });
    }
}
