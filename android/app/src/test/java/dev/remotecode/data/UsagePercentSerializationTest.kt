package dev.remotecode.data

import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Test

class UsagePercentSerializationTest {
    @Test fun httpUsageRoundsFractionsAndKeepsIntegersAndDefaults() {
        val usage = AppJson.decodeFromString<UsageInfo>(
            """
            {
              "claude": {"windows": [
                {"label": "5h", "usedPercent": 49.5},
                {"label": "Week", "usedPercent": 50},
                {"label": "Other"}
              ]},
              "codex": {"windows": [{"label": "5h", "usedPercent": 74.4}]}
            }
            """.trimIndent(),
        )
        assertEquals(listOf(50, 50, 0), usage.claude!!.windows.map { it.usedPercent })
        assertEquals(74, usage.codex!!.windows.single().usedPercent)
    }

    @Test fun liveUsageRoundsFractionalJsonAndEncodesWholePercentages() {
        val event = AppJson.parseToJsonElement("""{"windows":[{"label":"Week","usedPercent":99.75}]}""")
        val usage = AppJson.decodeFromJsonElement<ProviderUsage>(event)
        val window = usage.windows.single()
        assertEquals(100, window.usedPercent)
        val encoded = AppJson.parseToJsonElement(AppJson.encodeToString(UsageWindow.serializer(), window)).jsonObject
        assertEquals("100", encoded.getValue("usedPercent").jsonPrimitive.content)
    }
}
