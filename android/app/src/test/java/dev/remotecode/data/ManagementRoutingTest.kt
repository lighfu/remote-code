package dev.remotecode.data

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.assertEquals
import org.junit.Test
import java.util.concurrent.TimeUnit

class ManagementRoutingTest {
    @Test fun sharedManagementKeepsProviderRoutesTimeoutsAndRemovalScope() = runBlocking {
        val calls = mutableListOf<Triple<String, Int, String?>>()
        val client = OkHttpClient.Builder().readTimeout(8, TimeUnit.SECONDS).addInterceptor { chain ->
            val request = chain.request()
            val body = request.body?.let { Buffer().also(it::writeTo).readUtf8() }
            calls += Triple(request.url.encodedPath, chain.readTimeoutMillis(), body)
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body((if (request.method == "GET") "[]" else "{}").toResponseBody()).build()
        }.build()
        val api = Api(client, testAppStrings).apply { server = ServerConfig("http://127.0.0.1:1", "token", "PC") }

        for (provider in listOf(Providers.CLAUDE, Providers.CODEX, Providers.ANTIGRAVITY)) {
            api.mcpList(provider)
            api.mcpRemove(provider, "example", "project")
            api.skills(provider)
        }

        val standardTimeout = 8_000
        val slowTimeout = 360_000
        assertEquals(
            listOf(
                Triple("/api/claude/mcp", slowTimeout, null),
                Triple("/api/claude/mcp/remove", slowTimeout, """{"name":"example","scope":"project"}"""),
                Triple("/api/claude/skills", slowTimeout, null),
                Triple("/api/manage/codex/mcp", standardTimeout, null),
                Triple("/api/manage/codex/mcp/remove", standardTimeout, """{"name":"example"}"""),
                Triple("/api/manage/codex/skills", standardTimeout, null),
                Triple("/api/manage/antigravity/mcp", standardTimeout, null),
                Triple("/api/manage/antigravity/mcp/remove", standardTimeout, """{"name":"example"}"""),
                Triple("/api/manage/antigravity/skills", standardTimeout, null),
            ),
            calls,
        )
    }
}
