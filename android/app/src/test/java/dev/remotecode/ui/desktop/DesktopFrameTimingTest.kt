package dev.remotecode.ui.desktop

import dev.remotecode.data.ApiException
import dev.remotecode.data.DesktopStreamHttpError
import java.io.InterruptedIOException
import javax.net.ssl.SSLHandshakeException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class DesktopFrameTimingTest {
    @Test fun expiredInputNoticeClearsOnlyAfterTheHostRevalidatesTheFrame() {
        val rejected = RejectedDesktopFrame("layout-a", 100, 3000)
        assertFalse(rejected.supersededBy("layout-a", 200, 3000))
        assertFalse(rejected.supersededBy("layout-a", 210, 2999))
        assertTrue(rejected.supersededBy("layout-a", 220, 3001))
        assertTrue(rejected.supersededBy("layout-b", 230, 2000))
        val legacy = RejectedDesktopFrame("layout", 100, null)
        assertFalse(legacy.supersededBy("layout", 100, null))
        assertTrue(legacy.supersededBy("layout", 200, null))
        assertTrue(RejectedDesktopFrame(null, 0, null).supersededBy("layout", 1, null))
    }

    @Test fun pollingRecoversStreamingWithBoundedBackoffAndSkipsUnsupportedHosts() {
        val retry = DesktopStreamRetry(true)
        var now = 100L
        assertTrue(retry.due(now))
        assertFalse(retry.streamReady)
        for (wait in listOf(1000, 2000, 4000, 8000, 16000, 30000, 30000)) {
            retry.interrupted(now)
            now += wait
            assertFalse(retry.due(now - 1))
            assertTrue(retry.due(now))
        }
        retry.received(now)
        assertTrue(retry.streamReady)
        retry.interrupted(now + 100)
        assertFalse(retry.streamReady)
        now += 30_100
        assertFalse(retry.due(now - 1))
        assertTrue(retry.due(now))

        retry.received(now)
        now += 10_000
        retry.received(now)
        retry.interrupted(now)
        assertEquals(3000L, retry.pollBudgetMs(now))
        assertFalse(retry.due(now + 999))
        assertTrue(retry.due(now + 1000))
        retry.unsupported()
        assertFalse(retry.due(now + 2_000_000))
        assertNull(retry.pollBudgetMs(now))
        assertFalse(DesktopStreamRetry(false).due(now))
    }

    @Test fun temporaryGatewayErrorsAndInterruptedBodiesRecoverWithoutRetryingAuthorizationErrors() {
        for (status in listOf(408, 423, 429, 503, 520, 522, 524, 530)) {
            assertTrue(temporaryDesktopFailure(ApiException("Temporary", status)))
            assertTrue(temporaryDesktopFailure(DesktopStreamHttpError(status)))
        }
        for (status in listOf(401, 403, 404, 501, 526)) {
            assertFalse(temporaryDesktopFailure(ApiException("Permanent", status)))
            assertFalse(temporaryDesktopFailure(DesktopStreamHttpError(status)))
        }
        val interrupted = InterruptedIOException("Response body stopped")
        assertTrue(temporaryDesktopFailure(interrupted))
        assertTrue(temporaryDesktopFailure(ApiException("Connection failed").apply { initCause(interrupted) }))
        assertFalse(temporaryDesktopFailure(SSLHandshakeException("Certificate rejected")))
    }

    @Test fun captureAndTransferTimeArePartOfTheFpsBudget() {
        assertEquals(76L, nextFrameDelay(1000, 1024, 10))
        assertEquals(0L, nextFrameDelay(1000, 1100, 10))
        assertEquals(0L, nextFrameDelay(1000, 1199, 10))
        assertEquals(34L, nextFrameDelay(1000, 1000, 30))
        assertEquals(17L, nextFrameDelay(1000, 1000, 60))
    }

    @Test fun receivedFpsCountsCompletedFramesAndFallsToZeroDuringAStall() {
        val rate = ReceivedFrameRate(0)
        for (arrival in 100L..2000L step 100) rate.record(arrival)
        assertEquals(10f, rate.fps(2000)!!, 0f)
        assertEquals(5f, rate.fps(3000)!!, 0f)
        assertEquals(0f, rate.fps(4000)!!, 0f)
        assertNull(ReceivedFrameRate(1000).fps(1500))
    }
}
