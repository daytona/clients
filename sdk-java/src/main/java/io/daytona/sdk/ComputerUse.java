// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import io.daytona.toolbox.client.api.ComputerUseApi;
import io.daytona.toolbox.client.model.AccessibilityInvokeRequest;
import io.daytona.toolbox.client.model.AccessibilityNodeRequest;
import io.daytona.toolbox.client.model.AccessibilityNodesResponse;
import io.daytona.toolbox.client.model.AccessibilitySetValueRequest;
import io.daytona.toolbox.client.model.AccessibilityTreeResponse;
import io.daytona.toolbox.client.model.ComputerUseStartResponse;
import io.daytona.toolbox.client.model.ComputerUseStatusResponse;
import io.daytona.toolbox.client.model.ComputerUseStopResponse;
import io.daytona.toolbox.client.model.DisplayInfoResponse;
import io.daytona.toolbox.client.model.FindAccessibilityNodesRequest;
import io.daytona.toolbox.client.model.KeyboardHotkeyRequest;
import io.daytona.toolbox.client.model.KeyboardKeyDownRequest;
import io.daytona.toolbox.client.model.KeyboardKeyUpRequest;
import io.daytona.toolbox.client.model.KeyboardPressRequest;
import io.daytona.toolbox.client.model.KeyboardTypeRequest;
import io.daytona.toolbox.client.model.ListRecordingsResponse;
import io.daytona.toolbox.client.model.MouseClickRequest;
import io.daytona.toolbox.client.model.MouseClickResponse;
import io.daytona.toolbox.client.model.MouseDownRequest;
import io.daytona.toolbox.client.model.MouseDragRequest;
import io.daytona.toolbox.client.model.MouseDragResponse;
import io.daytona.toolbox.client.model.MouseMoveRequest;
import io.daytona.toolbox.client.model.MousePositionResponse;
import io.daytona.toolbox.client.model.MouseScrollRequest;
import io.daytona.toolbox.client.model.MouseUpRequest;
import io.daytona.toolbox.client.model.Recording;
import io.daytona.toolbox.client.model.ScreenshotResponse;
import io.daytona.toolbox.client.model.ScrollResponse;
import io.daytona.toolbox.client.model.StartRecordingRequest;
import io.daytona.toolbox.client.model.StopRecordingRequest;
import io.daytona.toolbox.client.model.WindowsResponse;

import java.io.File;
import java.math.BigDecimal;
import java.util.Arrays;
import java.util.List;

/**
 * Desktop automation operations for a Sandbox.
 *
 * <p>Provides a Java facade for computer-use features including desktop session management,
 * screenshots, mouse and keyboard automation, display/window inspection, and screen recording.
 */
public class ComputerUse {
    private final ComputerUseApi computerUseApi;

    ComputerUse(ComputerUseApi computerUseApi) {
        this.computerUseApi = computerUseApi;
    }

    /**
     * Starts the computer-use desktop stack (VNC/noVNC and related processes).
     *
     * @return start response containing process status details
     */
    public ComputerUseStartResponse start() {
        return ExceptionMapper.callToolbox(computerUseApi::startComputerUse);
    }

    /**
     * Stops all computer-use desktop processes.
     *
     * @return stop response containing process status details
     */
    public ComputerUseStopResponse stop() {
        return ExceptionMapper.callToolbox(computerUseApi::stopComputerUse);
    }

    /**
     * Returns current computer-use status.
     *
     * @return overall computer-use status
     */
    public ComputerUseStatusResponse getStatus() {
        return ExceptionMapper.callToolbox(computerUseApi::getComputerUseStatus);
    }

    /**
     * Fetches the focused AT-SPI accessibility tree.
     *
     * @return accessibility tree response
     */
    public AccessibilityTreeResponse getAccessibilityTree() {
        return getAccessibilityTree(null, null, null);
    }

    /**
     * Fetches an AT-SPI accessibility tree.
     *
     * @param scope scope to inspect ({@code focused}, {@code pid}, or {@code all})
     * @param pid process ID when {@code scope} is {@code pid}
     * @param maxDepth max tree depth ({@code 0} for root only)
     * @return accessibility tree response
     */
    public AccessibilityTreeResponse getAccessibilityTree(String scope, Integer pid, Integer maxDepth) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.getAccessibilityTree(scope, pid, maxDepth));
    }

    /**
     * Finds AT-SPI accessibility nodes without filters.
     *
     * @return matching accessibility nodes
     */
    public AccessibilityNodesResponse findAccessibilityNodes() {
        return findAccessibilityNodes(null, null, null, null, null, null, null);
    }

    /**
     * Finds AT-SPI accessibility nodes matching the provided filters.
     *
     * @param scope search scope ({@code focused}, {@code pid}, or {@code all})
     * @param pid process ID when {@code scope} is {@code pid}
     * @param role accessibility role to match, such as {@code button}
     * @param name accessible name to match
     * @param nameMatch name match mode, such as {@code exact} or {@code substring}
     * @param states required accessibility states
     * @param limit maximum number of matches
     * @return matching accessibility nodes
     */
    public AccessibilityNodesResponse findAccessibilityNodes(
            String scope,
            Integer pid,
            String role,
            String name,
            String nameMatch,
            List<String> states,
            Integer limit
    ) {
        FindAccessibilityNodesRequest request = new FindAccessibilityNodesRequest()
                .scope(scope)
                .pid(pid)
                .role(role)
                .name(name)
                .nameMatch(nameMatch)
                .states(states)
                .limit(limit);
        return findAccessibilityNodes(request);
    }

    /**
     * Finds AT-SPI accessibility nodes using a generated toolbox request.
     *
     * @param request generated accessibility find request
     * @return matching accessibility nodes
     */
    public AccessibilityNodesResponse findAccessibilityNodes(FindAccessibilityNodesRequest request) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.findAccessibilityNodes(request));
    }

    /**
     * Focuses an AT-SPI accessibility node.
     *
     * @param id accessibility node ID
     */
    public void focusAccessibilityNode(String id) {
        AccessibilityNodeRequest request = new AccessibilityNodeRequest().id(id);
        ExceptionMapper.callToolbox(() -> computerUseApi.focusAccessibilityNode(request));
    }

    /**
     * Invokes an AT-SPI accessibility node's primary action.
     *
     * @param id accessibility node ID
     */
    public void invokeAccessibilityNode(String id) {
        invokeAccessibilityNode(id, null);
    }

    /**
     * Invokes an AT-SPI accessibility node action.
     *
     * @param id accessibility node ID
     * @param action action name, or {@code null} for the primary action
     */
    public void invokeAccessibilityNode(String id, String action) {
        AccessibilityInvokeRequest request = new AccessibilityInvokeRequest().id(id).action(action);
        ExceptionMapper.callToolbox(() -> computerUseApi.invokeAccessibilityNode(request));
    }

    /**
     * Sets an AT-SPI accessibility node value.
     *
     * @param id accessibility node ID
     * @param value value to write
     */
    public void setAccessibilityNodeValue(String id, String value) {
        AccessibilitySetValueRequest request = new AccessibilitySetValueRequest().id(id).value(value);
        ExceptionMapper.callToolbox(() -> computerUseApi.setAccessibilityNodeValue(request));
    }

    /**
     * Captures a full-screen screenshot without cursor.
     *
     * @return screenshot payload (base64 image and metadata)
     */
    public ScreenshotResponse takeScreenshot() {
        return takeScreenshot(false);
    }

    /**
     * Captures a full-screen screenshot.
     *
     * @param showCursor whether to render cursor in the screenshot
     * @return screenshot payload (base64 image and metadata)
     */
    public ScreenshotResponse takeScreenshot(boolean showCursor) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.takeScreenshot(showCursor));
    }

    /**
     * Captures a screenshot of a rectangular region without cursor.
     *
     * @param x region top-left X coordinate
     * @param y region top-left Y coordinate
     * @param width region width in pixels
     * @param height region height in pixels
     * @return region screenshot payload
     */
    public ScreenshotResponse takeRegionScreenshot(int x, int y, int width, int height) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.takeRegionScreenshot(x, y, width, height, false));
    }

    /**
     * Captures a compressed full-screen screenshot.
     *
     * @param format output image format (for example: {@code png}, {@code jpeg}, {@code webp})
     * @param quality compression quality (typically 1-100, format dependent)
     * @param scale screenshot scale factor (for example: {@code 0.5} for 50%)
     * @return compressed screenshot payload
     */
    public ScreenshotResponse takeCompressedScreenshot(String format, int quality, double scale) {
        return ExceptionMapper.callToolbox(
                () -> computerUseApi.takeCompressedScreenshot(false, format, quality, BigDecimal.valueOf(scale))
        );
    }

    /**
     * Performs a left mouse click at the given coordinates.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @return click response with resulting cursor position
     */
    public MouseClickResponse click(int x, int y) {
        return click(x, y, "left");
    }

    /**
     * Performs a mouse click at the given coordinates with a specific button.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @param button button type ({@code left}, {@code right}, {@code middle})
     * @return click response with resulting cursor position
     */
    public MouseClickResponse click(int x, int y, String button) {
        return click(x, y, button, false, null, null);
    }

    /**
     * Performs a mouse click with an explicit repeat count and modifier keys.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @param button button type ({@code left}, {@code right}, {@code middle})
     * @param clicks number of clicks to perform, from {@code 1} to {@code 10},
     *               or {@code null} for a single click
     * @param modifiers modifier keys held for the duration of the click. Canonical
     *                  names are {@code ctrl}, {@code alt}, {@code shift}, and
     *                  {@code cmd}; {@code null} holds no modifiers
     * @return click response with resulting cursor position
     */
    public MouseClickResponse click(int x, int y, String button, Integer clicks, List<String> modifiers) {
        return click(x, y, button, false, clicks, modifiers);
    }

    /**
     * Performs a mouse click with full control over double-click, repeat count, and modifiers.
     *
     * <p>When both {@code clicks} and {@code doubleClick} are supplied, {@code clicks} wins,
     * mirroring the toolbox API.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @param button button type ({@code left}, {@code right}, {@code middle})
     * @param doubleClick whether to perform a double-click
     * @param clicks number of clicks to perform, from {@code 1} to {@code 10},
     *               or {@code null} to keep the {@code doubleClick} behavior
     * @param modifiers modifier keys held for the duration of the click. Canonical
     *                  names are {@code ctrl}, {@code alt}, {@code shift}, and
     *                  {@code cmd}; {@code null} holds no modifiers
     * @return click response with resulting cursor position
     */
    public MouseClickResponse click(
            int x,
            int y,
            String button,
            boolean doubleClick,
            Integer clicks,
            List<String> modifiers
    ) {
        MouseClickRequest request = new MouseClickRequest()
                .x(x)
                .y(y)
                .button(button)
                ._double(doubleClick)
                .clicks(clicks)
                .modifiers(modifiers);
        return ExceptionMapper.callToolbox(() -> computerUseApi.click(request));
    }

    /**
     * Performs a double left-click at the given coordinates.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @return click response with resulting cursor position
     */
    public MouseClickResponse doubleClick(int x, int y) {
        return click(x, y, "left", true, null, null);
    }

    /**
     * Presses and holds the left mouse button at the current cursor position.
     *
     * <p>The button stays held until a matching {@code mouseUp} call. Modifier keys are not
     * part of the press itself; hold them with {@link #keyDown(String)} around the press.
     *
     * @return mouse position after the button press
     */
    public MousePositionResponse mouseDown() {
        return mouseDown("left");
    }

    /**
     * Presses and holds a mouse button at the current cursor position.
     *
     * @param button button to press ({@code left}, {@code right}, {@code middle})
     * @return mouse position after the button press
     */
    public MousePositionResponse mouseDown(String button) {
        MouseDownRequest request = new MouseDownRequest().button(button);
        return ExceptionMapper.callToolbox(() -> computerUseApi.mouseDown(request));
    }

    /**
     * Moves to the given coordinates and presses and holds the left mouse button there.
     *
     * @param x X coordinate to move to before pressing
     * @param y Y coordinate to move to before pressing
     * @return mouse position after the button press
     */
    public MousePositionResponse mouseDown(int x, int y) {
        return mouseDown(x, y, "left");
    }

    /**
     * Moves to the given coordinates and presses and holds a mouse button there.
     *
     * @param x X coordinate to move to before pressing
     * @param y Y coordinate to move to before pressing
     * @param button button to press ({@code left}, {@code right}, {@code middle})
     * @return mouse position after the button press
     */
    public MousePositionResponse mouseDown(int x, int y, String button) {
        MouseDownRequest request = new MouseDownRequest()
                .x(x)
                .y(y)
                .button(button);
        return ExceptionMapper.callToolbox(() -> computerUseApi.mouseDown(request));
    }

    /**
     * Releases the left mouse button at the current cursor position.
     *
     * @return mouse position after the button release
     */
    public MousePositionResponse mouseUp() {
        return mouseUp("left");
    }

    /**
     * Releases a held mouse button at the current cursor position.
     *
     * @param button button to release ({@code left}, {@code right}, {@code middle})
     * @return mouse position after the button release
     */
    public MousePositionResponse mouseUp(String button) {
        MouseUpRequest request = new MouseUpRequest().button(button);
        return ExceptionMapper.callToolbox(() -> computerUseApi.mouseUp(request));
    }

    /**
     * Moves to the given coordinates and releases the left mouse button there.
     *
     * <p>Pairing {@link #mouseDown(int, int)} with this method composes a manual
     * press-move-release drag.
     *
     * @param x X coordinate to move to before releasing
     * @param y Y coordinate to move to before releasing
     * @return mouse position after the button release
     */
    public MousePositionResponse mouseUp(int x, int y) {
        return mouseUp(x, y, "left");
    }

    /**
     * Moves to the given coordinates and releases a held mouse button there.
     *
     * @param x X coordinate to move to before releasing
     * @param y Y coordinate to move to before releasing
     * @param button button to release ({@code left}, {@code right}, {@code middle})
     * @return mouse position after the button release
     */
    public MousePositionResponse mouseUp(int x, int y, String button) {
        MouseUpRequest request = new MouseUpRequest()
                .x(x)
                .y(y)
                .button(button);
        return ExceptionMapper.callToolbox(() -> computerUseApi.mouseUp(request));
    }

    /**
     * Moves the mouse cursor to the given coordinates.
     *
     * @param x target X coordinate
     * @param y target Y coordinate
     * @return new mouse position
     */
    public MousePositionResponse moveMouse(int x, int y) {
        MouseMoveRequest request = new MouseMoveRequest().x(x).y(y);
        return ExceptionMapper.callToolbox(() -> computerUseApi.moveMouse(request));
    }

    /**
     * Returns current mouse position.
     *
     * @return current mouse cursor coordinates
     */
    public MousePositionResponse getMousePosition() {
        return ExceptionMapper.callToolbox(computerUseApi::getMousePosition);
    }

    /**
     * Drags the mouse from one point to another using the left button.
     *
     * @param startX drag start X coordinate
     * @param startY drag start Y coordinate
     * @param endX drag end X coordinate
     * @param endY drag end Y coordinate
     * @return drag response with resulting cursor position
     */
    public MouseDragResponse drag(int startX, int startY, int endX, int endY) {
        return drag(startX, startY, endX, endY, "left");
    }

    /**
     * Drags the mouse from one point to another using a specific button.
     *
     * @param startX drag start X coordinate
     * @param startY drag start Y coordinate
     * @param endX drag end X coordinate
     * @param endY drag end Y coordinate
     * @param button button held for the drag ({@code left}, {@code right}, {@code middle})
     * @return drag response with resulting cursor position
     */
    public MouseDragResponse drag(int startX, int startY, int endX, int endY, String button) {
        return drag(startX, startY, endX, endY, button, null);
    }

    /**
     * Drags the mouse from one point to another with modifier keys held down.
     *
     * @param startX drag start X coordinate
     * @param startY drag start Y coordinate
     * @param endX drag end X coordinate
     * @param endY drag end Y coordinate
     * @param button button held for the drag ({@code left}, {@code right}, {@code middle})
     * @param modifiers modifier keys held for the duration of the drag. Canonical
     *                  names are {@code ctrl}, {@code alt}, {@code shift}, and
     *                  {@code cmd}; {@code null} holds no modifiers
     * @return drag response with resulting cursor position
     */
    public MouseDragResponse drag(
            int startX,
            int startY,
            int endX,
            int endY,
            String button,
            List<String> modifiers
    ) {
        MouseDragRequest request = new MouseDragRequest()
                .startX(startX)
                .startY(startY)
                .endX(endX)
                .endY(endY)
                .button(button)
                .modifiers(modifiers);
        return ExceptionMapper.callToolbox(() -> computerUseApi.drag(request));
    }

    /**
     * Scrolls at the given coordinates.
     *
     * <p>The current toolbox API supports directional scrolling ({@code up}/{@code down}) with an
     * amount. This method maps {@code deltaY} to vertical scroll direction and magnitude.
     * If {@code deltaY} is {@code 0}, {@code deltaX} is used as a fallback.
     *
     * @param x anchor X coordinate
     * @param y anchor Y coordinate
     * @param deltaX horizontal delta (used only when {@code deltaY == 0})
     * @param deltaY vertical delta
     * @return scroll response indicating operation success
     */
    public ScrollResponse scroll(int x, int y, int deltaX, int deltaY) {
        return scroll(x, y, deltaX, deltaY, null);
    }

    /**
     * Scrolls at the given coordinates with modifier keys held down.
     *
     * <p>Delta-to-direction mapping is identical to {@link #scroll(int, int, int, int)}: this
     * form only resolves vertical directions ({@code up}/{@code down}). Use
     * {@link #scroll(int, int, String, int, List)} for horizontal scrolling.
     *
     * @param x anchor X coordinate
     * @param y anchor Y coordinate
     * @param deltaX horizontal delta (used only when {@code deltaY == 0})
     * @param deltaY vertical delta
     * @param modifiers modifier keys held for the duration of the scroll. Canonical
     *                  names are {@code ctrl}, {@code alt}, {@code shift}, and
     *                  {@code cmd}; {@code null} holds no modifiers
     * @return scroll response indicating operation success
     */
    public ScrollResponse scroll(int x, int y, int deltaX, int deltaY, List<String> modifiers) {
        int effectiveDelta = deltaY != 0 ? deltaY : deltaX;
        String direction = effectiveDelta < 0 ? "up" : "down";
        int amount = Math.abs(effectiveDelta);

        return scroll(x, y, direction, amount, modifiers);
    }

    /**
     * Scrolls at the given coordinates in an explicit direction.
     *
     * @param x anchor X coordinate
     * @param y anchor Y coordinate
     * @param direction scroll direction ({@code up}, {@code down}, {@code left}, {@code right})
     * @param amount number of scroll steps
     * @return scroll response indicating operation success
     */
    public ScrollResponse scroll(int x, int y, String direction, int amount) {
        return scroll(x, y, direction, amount, null);
    }

    /**
     * Scrolls at the given coordinates in an explicit direction with modifier keys held down.
     *
     * @param x anchor X coordinate
     * @param y anchor Y coordinate
     * @param direction scroll direction ({@code up}, {@code down}, {@code left}, {@code right})
     * @param amount number of scroll steps
     * @param modifiers modifier keys held for the duration of the scroll. Canonical
     *                  names are {@code ctrl}, {@code alt}, {@code shift}, and
     *                  {@code cmd}; {@code null} holds no modifiers
     * @return scroll response indicating operation success
     */
    public ScrollResponse scroll(int x, int y, String direction, int amount, List<String> modifiers) {
        MouseScrollRequest request = new MouseScrollRequest()
                .x(x)
                .y(y)
                .direction(direction)
                .amount(amount)
                .modifiers(modifiers);
        return ExceptionMapper.callToolbox(() -> computerUseApi.scroll(request));
    }

    /**
     * Types text using keyboard automation.
     *
     * @param text text to type
     */
    public void typeText(String text) {
        KeyboardTypeRequest request = new KeyboardTypeRequest().text(text);
        ExceptionMapper.callToolbox(() -> computerUseApi.typeText(request));
    }

    /**
     * Presses a single key.
     *
     * @param key key to press. Canonical names include {@code enter}, {@code escape},
     *            {@code tab}, letters, digits, unshifted punctuation, function keys,
     *            and grammar-safe numpad names such as {@code num_plus}. Named keys are
     *            case-insensitive, and common aliases such as {@code Return} and
     *            {@code Escape} are normalized.
     */
    public void pressKey(String key) {
        KeyboardPressRequest request = new KeyboardPressRequest().key(key);
        ExceptionMapper.callToolbox(() -> computerUseApi.pressKey(request));
    }

    /**
     * Presses a key combination as a hotkey sequence.
     *
     * <p>Keys are joined with {@code +} before being sent (for example,
     * {@code pressHotkey("ctrl", "shift", "t") -> "ctrl+shift+t"}). The resulting
     * value is a single atomic chord and uses the same normalized key contract as
     * {@link #pressKey(String)}.
     *
     * @param keys hotkey parts to combine
     */
    public void pressHotkey(String... keys) {
        String joined = String.join("+", Arrays.asList(keys));
        KeyboardHotkeyRequest request = new KeyboardHotkeyRequest().keys(joined);
        ExceptionMapper.callToolbox(() -> computerUseApi.pressHotkey(request));
    }

    /**
     * Presses and holds a key until a matching {@link #keyUp(String)} call.
     *
     * <p>Unlike {@link #pressHotkey(String...)}, which sends one atomic chord, this leaves the
     * key physically held so other actions can happen underneath it (for example, holding
     * {@code shift} across a drag). Always pair it with {@link #keyUp(String)}.
     *
     * @param key key to hold down. Modifiers use the canonical names {@code ctrl},
     *            {@code alt}, {@code shift}, and {@code cmd}; all other keys follow the same
     *            normalized contract as {@link #pressKey(String)}
     */
    public void keyDown(String key) {
        KeyboardKeyDownRequest request = new KeyboardKeyDownRequest().key(key);
        ExceptionMapper.callToolbox(() -> computerUseApi.keyDown(request));
    }

    /**
     * Releases a key that is currently held down by {@link #keyDown(String)}.
     *
     * @param key key to release, using the same names accepted by {@link #keyDown(String)}
     */
    public void keyUp(String key) {
        KeyboardKeyUpRequest request = new KeyboardKeyUpRequest().key(key);
        ExceptionMapper.callToolbox(() -> computerUseApi.keyUp(request));
    }

    /**
     * Returns display configuration information.
     *
     * @return display information including available displays and their geometry
     */
    public DisplayInfoResponse getDisplayInfo() {
        return ExceptionMapper.callToolbox(computerUseApi::getDisplayInfo);
    }

    /**
     * Returns currently open windows.
     *
     * @return window list and metadata
     */
    public WindowsResponse getWindows() {
        return ExceptionMapper.callToolbox(computerUseApi::getWindows);
    }

    /**
     * Starts a recording with default options. See {@link #startRecording(String)}.
     *
     * @return newly started recording metadata
     */
    public Recording startRecording() {
        return startRecording(null);
    }

    /**
     * Starts a recording with an optional label.
     *
     * <p>Returns once the screen is being captured. A recording whose capture fails after it
     * started is reported with status {@code failed} by {@link #stopRecording(String)},
     * {@link #getRecording(String)} and {@link #listRecordings()}.
     *
     * @param label optional recording label
     * @return newly started recording metadata
     * @throws io.daytona.sdk.exception.DaytonaConflictException with {@code getCode()}
     *         {@code RECORDING_CAPTURE_FAILED} (HTTP 409) when the screen cannot be captured, for
     *         example with no X display or no active Windows console session; the message carries
     *         the underlying error
     */
    public Recording startRecording(String label) {
        StartRecordingRequest request = new StartRecordingRequest().label(label);
        return ExceptionMapper.callToolbox(() -> computerUseApi.startRecording(request));
    }

    /**
     * Stops an active recording.
     *
     * <p>A successful return does not mean the file is usable: check the status first. Only a
     * {@code completed} recording has a usable file at its file path. {@code failed} means the
     * recording did not complete cleanly (ffmpeg ended on its own, exited with an error or had to
     * be killed), and its file may be partial or unplayable. Treat any other value as not usable.
     * Older sandbox daemons throw a not-found exception instead when the recording's capture had
     * already ended on its own.
     *
     * <pre>{@code
     * Recording result = sandbox.computerUse.stopRecording(recording.getId());
     * if ("completed".equals(result.getStatus())) {
     *     System.out.println("Saved to: " + result.getFilePath());
     * } else {
     *     System.out.println("Recording " + result.getId() + " ended with status " + result.getStatus());
     * }
     * }</pre>
     *
     * @param id recording identifier
     * @return finalized recording metadata
     */
    public Recording stopRecording(String id) {
        StopRecordingRequest request = new StopRecordingRequest().id(id);
        return ExceptionMapper.callToolbox(() -> computerUseApi.stopRecording(request));
    }

    /**
     * Lists all recordings for the current sandbox session.
     *
     * <p>A recording that did not complete cleanly stays in the list with status {@code failed}.
     * A recording with status {@code recording} is still live. Check a recording's status as
     * described on {@link #stopRecording(String)} before using its file.
     *
     * @return recordings list response
     */
    public ListRecordingsResponse listRecordings() {
        return ExceptionMapper.callToolbox(computerUseApi::listRecordings);
    }

    /**
     * Returns metadata for a specific recording.
     *
     * <p>While the status is {@code recording} the recording is live, so do not use its file yet.
     * A recording whose capture failed is still returned, with status {@code failed}. Check a
     * recording's status as described on {@link #stopRecording(String)} before using its file.
     *
     * @param id recording identifier
     * @return recording details
     */
    public Recording getRecording(String id) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.getRecording(id));
    }

    /**
     * Downloads a recording file.
     *
     * @param id recording identifier
     * @return downloaded temporary/local file handle returned by the API client
     */
    public File downloadRecording(String id) {
        return ExceptionMapper.callToolbox(() -> computerUseApi.downloadRecording(id));
    }

    /**
     * Deletes a recording.
     *
     * @param id recording identifier
     */
    public void deleteRecording(String id) {
        ExceptionMapper.runToolbox(() -> computerUseApi.deleteRecording(id));
    }
}
