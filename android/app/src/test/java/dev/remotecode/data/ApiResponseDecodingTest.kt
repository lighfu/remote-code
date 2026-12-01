package dev.remotecode.data

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.SerializationException
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.TimeUnit

class ApiResponseDecodingTest {
    private data class ProjectWrite(val method: String, val path: String, val readTimeoutMs: Int, val body: String?, val auth: String?)

    @Test fun favoritesRootsAndListingsKeepDirectoryFieldDefaults() {
        val rows = """[
            {"path":"C:/one","name":"One","oldField":{}},
            {"path":"C:/two","name":"Two","git":null},
            {"path":"C:/three","name":"Three","git":true}
        ]"""
        val dirs = AppJson.decodeFromString<DirsInfo>("""{"favorites":$rows,"roots":$rows}""")
        val listing = AppJson.decodeFromString<FsListing>("""{"path":"C:/","dirs":$rows}""")
        assertEquals(listOf(FsDir("One", "C:/one"), FsDir("Two", "C:/two"), FsDir("Three", "C:/three", true)), dirs.favorites)
        assertEquals(dirs.favorites, dirs.roots)
        assertEquals(dirs.favorites, listing.dirs)
    }

    @Test fun strictResponsesAndLegacyDefaultsRemainDistinct() = runBlocking {
        val bodies = mutableMapOf<String, String>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val path = request.url.encodedPath
            request.body?.let { bodies[path] = Buffer().also(it::writeTo).readUtf8() }
            val response = if (path == "/api/sessions/chat") """{"id":"chat","provider":"claude","title":"Test","cwd":""}""" else ""
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(response.toResponseBody()).build()
        }.build()
        val api = Api(client, testAppStrings).apply { server = ServerConfig("http://127.0.0.1:1", "token", "PC") }

        assertEquals(GitActionResult(), api.gitAction("chat", "fetch"))
        val strictError = runCatching { api.projectFiles("chat") }.exceptionOrNull()
        assertTrue(strictError is SerializationException)

        api.setModel("chat", null, null)
        api.setCompactWindow("chat", null)
        assertEquals("""{"model":null,"effort":null}""", bodies["/api/sessions/chat"])
        assertEquals("""{"tokens":null}""", bodies["/api/sessions/chat/compact-window"])

        api.patch("chat", title = "", fastMode = false)
        assertEquals("""{"title":"","fastMode":false}""", bodies["/api/sessions/chat"])
    }

    @Test fun projectWritesKeepTheirOwnTimeoutAndDoNotCrossServerScopes() = runBlocking {
        val writes = mutableListOf<ProjectWrite>()
        val client = OkHttpClient.Builder().readTimeout(8, TimeUnit.SECONDS).addInterceptor { chain ->
            val request = chain.request()
            val body = request.body?.let { Buffer().also(it::writeTo).readUtf8() }
            writes += ProjectWrite(request.method, request.url.encodedPath, chain.readTimeoutMillis(), body, request.header("Authorization"))
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("{}".toResponseBody()).build()
        }.build()
        val target = ServerConfig("http://127.0.0.1:1", "active", "PC")
        val api = Api(client, testAppStrings).apply { server = target }
        val document = ProjectDocument(root = "project", path = "file", revision = "revision")
        api.saveProjectFile("chat", document, "private text", target)
        val fileLog = NetLog.entries.value.last()
        assertNull(fileLog.request)
        assertNull(fileLog.response)

        val entry = ProjectEntryInfo(root = document.root, path = document.path, version = "entry-version")
        api.projectAction("chat", entry, "delete", expectedServer = target)
        val stale = runCatching { api.projectAction("chat", entry, "delete", expectedServer = target.copy(token = "old")) }
        assertEquals(409, (stale.exceptionOrNull() as? ApiException)?.code)
        assertEquals(listOf(
            ProjectWrite("POST", "/api/sessions/chat/project/file", 8_000,
                """{"root":"project","path":"file","text":"private text","revision":"revision"}""", "Bearer active"),
            ProjectWrite("POST", "/api/sessions/chat/project/action", 360_000,
                """{"root":"project","path":"file","version":"entry-version","action":"delete","confirm":true}""", "Bearer active"),
        ), writes)
    }
}
