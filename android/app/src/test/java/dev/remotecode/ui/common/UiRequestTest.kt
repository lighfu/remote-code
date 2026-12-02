package dev.remotecode.ui.common

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class UiRequestTest {
    @Test fun pollsImmediatelyAndStopsBeforeSchedulingAnotherDelay() = runBlocking {
        val events = mutableListOf<String>()
        suspend fun poll() {
            var reads = 0
            pollWhileActive({ events += "delay"; 0L }) {
                events += "read"
                if (++reads == 3) return
            }
        }
        poll()
        assertEquals(listOf("read", "delay", "read", "delay", "read"), events)
    }

    @Test fun requestErrorsReturnFallbackBeforeCompletion() = runBlocking {
        val events = mutableListOf<String>()
        val result = runUiRequest(
            onError = { events += it.message.orEmpty(); "fallback" },
            onComplete = { events += "complete" },
        ) {
            throw IllegalStateException("request failed")
        }
        assertEquals("fallback", result)
        assertEquals(listOf("request failed", "complete"), events)
    }

    @Test fun aReadCanKeepAnExistingErrorWhileLoading() = runBlocking {
        val state = UiRead(initiallyLoading = true) { throw it }
        assertTrue(state.loading)
        state.error = "another source failed"
        state.load(clearError = false) {
            assertTrue(state.loading)
            assertEquals("another source failed", state.error)
        }
        assertFalse(state.loading)
        assertEquals("another source failed", state.error)

        state.load { assertEquals(null, state.error) }
        assertFalse(state.loading)
    }

    @Test fun cancellationSkipsFallbackAndStillCompletes() = runBlocking {
        val events = mutableListOf<String>()
        val cancellation = CancellationException("dismissed")
        val thrown = runCatching {
            runUiRequest(
                onError = { events += "error" },
                onComplete = { events += "complete" },
            ) {
                throw cancellation
            }
        }.exceptionOrNull()
        assertSame(cancellation, thrown)
        assertEquals(listOf("complete"), events)
    }

    @Test fun submissionStaysBusyThroughSuspendingErrorAndCleanup() = runBlocking {
        val submission = UiSubmission(this)
        val events = mutableListOf<String>()
        val errorStarted = CompletableDeferred<Unit>()
        val resumeError = CompletableDeferred<Unit>()
        val result = CompletableDeferred<String>()

        submission.launch(
            catchCancellation = true,
            onError = {
                events += "error"
                errorStarted.complete(Unit)
                resumeError.await()
                "fallback"
            },
            beforeFinish = {
                assertTrue(submission.running)
                events += "cleanup"
            },
            onComplete = {
                assertFalse(submission.running)
                events += "complete"
            },
            onResult = {
                assertFalse(submission.running)
                events += "result"
                result.complete(it)
            },
        ) { throw CancellationException("request stopped") }

        errorStarted.await()
        assertTrue(submission.running)
        resumeError.complete(Unit)
        assertEquals("fallback", result.await())
        assertEquals(listOf("error", "cleanup", "complete", "result"), events)
    }
}
