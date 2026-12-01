// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk.exception;

/**
 * Raised when a Daytona service does not accept the request's credentials (HTTP 401).
 *
 * <p>Usually the API key or token is missing, invalid or expired. A 401 can also have
 * other causes, so check the message before treating the key as bad: for example, when
 * the deployment runs a dedicated Analytics API for historical sandbox metrics, it also
 * answers 401 for a deleted sandbox or a rate-limited access check.
 *
 * <pre>{@code
 * try {
 *     daytona.sandbox().create();
 * } catch (DaytonaAuthenticationException e) {
 *     System.err.println("Credentials not accepted: " + e.getMessage());
 * }
 * }</pre>
 */
public class DaytonaAuthenticationException extends DaytonaException {
    /** HTTP status code carried by every instance of this class. */
    public static final int STATUS_CODE = 401;

    /**
     * Creates an authentication exception.
     *
     * @param message error description from the API
     */
    public DaytonaAuthenticationException(String message) {
        super(STATUS_CODE, message);
    }

    /**
     * @param message error description from the API
     * @param cause root cause
     */
    public DaytonaAuthenticationException(String message, Throwable cause) {
        super(STATUS_CODE, message, cause);
    }

    public DaytonaAuthenticationException(String message, String code, String source) {
        super(STATUS_CODE, message, code, source);
    }

    public DaytonaAuthenticationException(String message, Throwable cause, String code, String source) {
        super(STATUS_CODE, message, cause, code, source);
    }
}
