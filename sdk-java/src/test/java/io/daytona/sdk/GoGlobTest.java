// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package io.daytona.sdk;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

import java.nio.file.Files;
import java.nio.file.Path;

import static org.assertj.core.api.Assertions.assertThat;
import static org.junit.jupiter.api.Assumptions.assumeTrue;

class GoGlobTest {
    @TempDir
    Path dir;

    @Test
    void globSkipsDirectoriesItCannotRead() throws Exception {
        Files.createDirectories(dir.resolve("a/x"));
        Files.write(dir.resolve("a/x/f.txt"), new byte[0]);
        Files.createDirectories(dir.resolve("b/x"));
        Files.write(dir.resolve("b/x/f.txt"), new byte[0]);
        Path unreadable = dir.resolve("a/x");
        assumeTrue(unreadable.toFile().setReadable(false, false) && !Files.isReadable(unreadable),
                "requires directory permissions to be enforced");
        try {
            // Go's filepath.Glob leaves out a directory it cannot read and keeps the other matches.
            assertThat(GoGlob.glob(dir + "/*/x/*.txt")).containsExactly(dir.resolve("b/x/f.txt").toString());
        } finally {
            unreadable.toFile().setReadable(true, false);
        }
    }

    @Test
    void escapedPathsMatchLiterally() throws Exception {
        assumeTrue(java.io.File.separatorChar == '/', "Windows has no glob escape");
        Files.createDirectories(dir.resolve("ctx[1]"));
        Files.createDirectories(dir.resolve("ctx1"));
        Files.write(dir.resolve("ctx[1]/a.txt"), new byte[0]);
        Files.write(dir.resolve("ctx1/a.txt"), new byte[0]);

        assertThat(GoGlob.glob(GoGlob.escape(dir.resolve("ctx[1]").toString()) + "/*.txt"))
                .containsExactly(dir.resolve("ctx[1]/a.txt").toString());
        assertThat(GoGlob.glob(dir.resolve("ctx[1]") + "/*.txt")).containsExactly(dir.resolve("ctx1/a.txt").toString());
    }
}
