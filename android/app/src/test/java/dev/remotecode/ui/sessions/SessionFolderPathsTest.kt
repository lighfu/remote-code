package dev.remotecode.ui.sessions

import org.junit.Assert.assertEquals
import org.junit.Test

class SessionFolderPathsTest {
    @Test fun driveRootsUseTheDriveNameDespiteSeparatorOnlyServerLabels() {
        assertEquals("R:", sessionFolderName("R:\\", "\\"))
        assertEquals("d:", sessionFolderName("d:/", "/"))
        assertEquals("", sessionFolderParent("R:\\"))
        assertEquals(listOf("R:" to "R:\\", "code" to "R:\\code"), sessionFolderBreadcrumbs("R:\\code"))
    }

    @Test fun networkBreadcrumbsStartAtTheShareAndKeepTheOriginalPath() {
        val share = "\\\\server\\share"
        val child = "$share\\projects"
        assertEquals(share, sessionFolderName("$share\\", "\\"))
        assertEquals("", sessionFolderParent(share))
        assertEquals(listOf(share to "$share\\", "projects" to child), sessionFolderBreadcrumbs(child))
        val extendedShare = "\\\\?\\UNC\\server\\share"
        assertEquals(extendedShare, sessionFolderName("$extendedShare\\", "\\"))
    }

    @Test fun retainsOrdinaryFolderLabelsAndPosixBreadcrumbs() {
        assertEquals("Home", sessionFolderName("/home/user", "Home"))
        assertEquals("project", sessionFolderName("R:\\code\\project\\"))
        assertEquals("R:/code", sessionFolderParent("R:\\code\\project\\"))
        assertEquals(listOf("/" to "/", "home" to "/home", "user" to "/home/user"), sessionFolderBreadcrumbs("/home/user"))
    }
}
