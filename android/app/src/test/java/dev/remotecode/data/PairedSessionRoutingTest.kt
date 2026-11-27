package dev.remotecode.data

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.assertEquals
import org.junit.Test

class PairedSessionRoutingTest {
    @Test fun requestsFromAnOldHostDoNotReachTheNewHost() = runBlocking {
        val oldHost = ServerConfig("https://old.example", "old-token", "Old PC")
        val newHost = ServerConfig("https://new.example", "new-token", "New PC")
        val requested = mutableListOf<String>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            requested.add(request.url.toString())
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("{}".toResponseBody()).build()
        }.build()
        val api = Api(client, strings = testAppStrings).apply { server = newHost }

        suspend fun assertServerChanged(call: suspend () -> Unit) {
            val failure = runCatching { call() }.exceptionOrNull() as? ApiException
            assertEquals(409, failure?.code)
        }

        assertServerChanged { api.history(Providers.CLAUDE, expectedServer = oldHost) }
        assertServerChanged { api.import(Providers.CLAUDE, HistoryItem("external", "Existing session"), expectedServer = oldHost) }
        assertServerChanged { api.openAgentChat("chat", Providers.CLAUDE, "agent", "Review", expectedServer = oldHost) }
        assertServerChanged { api.openAgentChat("chat", Providers.CODEX, "agent", "Review", expectedServer = oldHost) }
        assertServerChanged { api.respond("chat", "approval", choice = "allow", expectedServer = oldHost) }
        assertServerChanged { api.delete("chat", expectedServer = oldHost) }
        api.respond("chat", "approval", choice = "allow", expectedServer = newHost)

        assertEquals(listOf("https://new.example/api/sessions/chat/respond"), requested)
    }

    @Test fun onlyExplicitComposerSendsCarryTheKeyToThePairedAddress() = runBlocking {
        val key = "a".repeat(64)
        val url = "https://paired.example"
        val host = ServerConfig(url, "token", "PC", composerCredential = composerCredential(url, key))
        val observed = mutableListOf<Pair<String, String?>>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            observed.add(request.url.toString() to request.header("X-Remote-Code-Composer-Key"))
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("""{"ok":true,"queued":true}""".toResponseBody()).build()
        }.build()
        val api = Api(client, strings = testAppStrings).apply { server = host }

        assertEquals(false, api.send("chat", "ordinary", emptyList(), expectedServer = host))
        assertEquals(true, api.send("chat", "typed", emptyList(), expectedServer = host, manualClaudeComposer = true))
        val differentRoute = host.copy(url = "https://different.example")
        api.server = differentRoute
        val failure = runCatching { api.send("chat", "typed", emptyList(), expectedServer = differentRoute, manualClaudeComposer = true) }.exceptionOrNull()
        assertEquals(ApiException::class.java, failure?.javaClass)
        assertEquals(listOf("$url/api/sessions/chat/messages" to null, "$url/api/sessions/chat/messages" to key), observed)
    }

    @Test fun agentChatsUseEachProvidersOpenRoute() = runBlocking {
        val host = ServerConfig("https://pc.example", "paired-token", "PC")
        val paths = mutableListOf<String>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            paths.add(request.url.encodedPath)
            assertEquals("POST", request.method)
            val body = Buffer()
            request.body!!.writeTo(body)
            val expectedBody = buildJsonObject {
                put("entryId", "agent")
                put("title", "Review")
            }
            assertEquals(expectedBody, AppJson.parseToJsonElement(body.readUtf8()))
            val provider = if (request.url.encodedPath.contains("/workflow/")) Providers.CLAUDE else Providers.CODEX
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("""{"id":"child-$provider","provider":"$provider","title":"Review","cwd":"/project"}""".toResponseBody()).build()
        }.build()
        val api = Api(client, strings = testAppStrings).apply { server = host }

        assertEquals("child-claude", api.openAgentChat("chat", Providers.CLAUDE, "agent", "Review", host).id)
        assertEquals("child-codex", api.openAgentChat("chat", Providers.CODEX, "agent", "Review", host).id)
        assertEquals(listOf("/api/sessions/chat/workflow/agent/open", "/api/sessions/chat/agent/open"), paths)
    }
}
