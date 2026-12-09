package app.agyremote.android.ui

import app.agyremote.android.net.AccountQuota
import app.agyremote.android.net.AutoSwapStatus
import app.agyremote.android.net.ConnectionState
import app.agyremote.android.net.FileDiff
import app.agyremote.android.net.QuotaBucket
import app.agyremote.android.net.QuotaGroup
import app.agyremote.android.net.RpcEvent
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.SwapSnapshot
import app.agyremote.android.net.SwapSnapshotResult
import app.agyremote.android.ui.chat.ChatRpcTransport
import app.agyremote.android.ui.diff.DiffLineKind
import app.agyremote.android.ui.diff.DiffParser
import app.agyremote.android.ui.quota.QuotaViewModel
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class QuotaAndDiffViewModelTest {

    private val testDispatcher = UnconfinedTestDispatcher()
    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private class FakeTransport : ChatRpcTransport {
        private val _events = MutableSharedFlow<RpcEvent>(extraBufferCapacity = 32)
        override val events: SharedFlow<RpcEvent> = _events.asSharedFlow()

        private val _connectionState = MutableStateFlow(ConnectionState.CONNECTED)
        override val connectionState: StateFlow<ConnectionState> = _connectionState.asStateFlow()

        val recordedCalls = mutableListOf<Pair<String, JsonElement>>()
        var handler: (String, JsonElement) -> Result<JsonElement> = { _, _ ->
            Result.success(buildJsonObject { put("ok", true) })
        }

        override suspend fun rpc(method: String, params: JsonElement): Result<JsonElement> {
            recordedCalls += method to params
            return handler(method, params)
        }

        fun emitSwapUpdated(snapshot: SwapSnapshot) {
            _events.tryEmit(RpcEvent.SwapUpdated(snapshot))
        }
    }

    @Before
    fun setUp() {
        Dispatchers.setMain(testDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    @Test
    fun quotaSheetSeparates4ProAndCollapsible4FreeAccounts() = runTest {
        val transport = FakeTransport()
        val proList = (1..4).map { idx ->
            AccountQuota(
                email = "pro$idx@example.com",
                maskedEmail = "p***$idx@example.com",
                name = "Pro $idx",
                tierId = "g1-pro-tier",
                tierName = "Pro",
                isPro = true,
                active = idx == 1,
                hasToken = true,
                groups = listOf(
                    QuotaGroup(
                        id = "claude",
                        name = "Claude",
                        buckets = listOf(
                            QuotaBucket(
                                id = "claude-4",
                                name = "Claude 4",
                                remainingFraction = (1.0 - idx * 0.15).coerceAtLeast(0.1),
                                resetAt = "2026-12-09T06:00:00Z",
                            )
                        )
                    )
                )
            )
        }
        val freeList = (1..4).map { idx ->
            AccountQuota(
                email = "free$idx@example.com",
                maskedEmail = "f***$idx@example.com",
                name = "Free $idx",
                tierId = "free-tier",
                tierName = "Free",
                isPro = false,
                active = false,
                hasToken = true,
                groups = listOf(
                    QuotaGroup(
                        id = "gemini",
                        name = "Gemini",
                        buckets = listOf(
                            QuotaBucket(
                                id = "gemini-pro",
                                name = "Gemini",
                                remainingFraction = 0.9,
                                resetAt = "2026-12-09T08:00:00Z",
                            )
                        )
                    )
                )
            )
        }
        val snapshot = SwapSnapshot(
            activeEmail = "pro1@example.com",
            proAccounts = proList,
            freeAccounts = freeList,
            autoSwap = AutoSwapStatus(
                enabled = true,
                mode = "auto",
                excludeFreeTier = true,
                circuitOpen = false,
                swaps1h = 1,
                maxSwapsPerHour = 6,
            ),
            recommendedEmail = "pro2@example.com",
            fetchedAt = "2026-12-09T01:00:00Z",
        )

        val vm = QuotaViewModel(transport = transport, initialMaskEmails = true)
        vm.applySnapshot(snapshot)

        val initial = vm.uiState.value
        assertEquals(4, initial.proAccounts.size)
        assertEquals(4, initial.freeAccounts.size)
        assertFalse(initial.freeSectionExpanded)
        assertTrue(initial.maskEmails)
        assertEquals("p***1@example.com", initial.proAccounts.first().displayEmail)
        assertEquals("f***1@example.com", initial.freeAccounts.first().displayEmail)
        assertTrue(initial.proAccounts.first().active)
        assertTrue(initial.proAccounts[1].isRecommended)

        // Toggle masked email off -> full emails visible
        vm.setMaskEmails(false)
        assertFalse(vm.uiState.value.maskEmails)
        assertEquals("pro1@example.com", vm.uiState.value.proAccounts.first().displayEmail)
        assertEquals("free1@example.com", vm.uiState.value.freeAccounts.first().displayEmail)

        // Expand free accounts section
        vm.toggleFreeSectionExpanded()
        assertTrue(vm.uiState.value.freeSectionExpanded)

        // Trigger switch RPC and verify new snapshot applied
        val switchedSnap = snapshot.copy(
            activeEmail = "pro2@example.com",
            proAccounts = proList.map { it.copy(active = it.email == "pro2@example.com") },
        )
        transport.handler = { method, _ ->
            when (method) {
                RpcMethod.SWAP_SWITCH -> Result.success(json.encodeToJsonElement(SwapSnapshotResult(switchedSnap)))
                RpcMethod.SWAP_NEXT -> Result.success(json.encodeToJsonElement(SwapSnapshotResult(switchedSnap)))
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }
        vm.switchToAccount("pro2@example.com")
        val switchCall = transport.recordedCalls.last()
        assertEquals(RpcMethod.SWAP_SWITCH, switchCall.first)
        assertEquals("pro2@example.com", switchCall.second.jsonObject["account"]?.jsonPrimitive?.content)
        assertEquals("pro2@example.com", vm.uiState.value.activeEmail)
        assertTrue(vm.uiState.value.proAccounts[1].active)

        vm.nextAccount()
        assertEquals(RpcMethod.SWAP_NEXT, transport.recordedCalls.last().first)

        // Push event update
        val pushedSnap = switchedSnap.copy(activeEmail = "pro3@example.com")
        transport.emitSwapUpdated(pushedSnap)
        assertEquals("pro3@example.com", vm.uiState.value.activeEmail)
    }

    @Test
    fun diffParserClassifiesAddedRemovedHunkAndContextLines() {
        val rawDiff = """
            diff --git a/app/MainActivity.kt b/app/MainActivity.kt
            index 1111111..2222222 100644
            --- a/app/MainActivity.kt
            +++ b/app/MainActivity.kt
            @@ -10,4 +10,5 @@ class MainActivity {
             val a = 1
            -val b = 2
            +val b = 3
            +val c = 4
             val d = 5
        """.trimIndent()

        val parsed = DiffParser.parse(
            FileDiff(
                path = "app/MainActivity.kt",
                binary = false,
                truncated = false,
                unifiedDiff = rawDiff,
            )
        )

        assertFalse(parsed.isBinary)
        assertFalse(parsed.isTruncated)
        assertNull(parsed.bannerMessage)
        assertEquals(2, parsed.addedCount)
        assertEquals(1, parsed.removedCount)
        assertEquals(1, parsed.hunks.size)

        val hunk = parsed.hunks.first()
        assertTrue(hunk.header.startsWith("@@ -10,4 +10,5 @@"))
        val hunkLines = hunk.lines
        assertEquals(DiffLineKind.HUNK_HEADER, hunkLines[0].kind)
        assertEquals(DiffLineKind.CONTEXT, hunkLines[1].kind)
        assertEquals(10, hunkLines[1].oldLineNumber)
        assertEquals(10, hunkLines[1].newLineNumber)

        assertEquals(DiffLineKind.REMOVED, hunkLines[2].kind)
        assertEquals(11, hunkLines[2].oldLineNumber)
        assertNull(hunkLines[2].newLineNumber)

        assertEquals(DiffLineKind.ADDED, hunkLines[3].kind)
        assertNull(hunkLines[3].oldLineNumber)
        assertEquals(11, hunkLines[3].newLineNumber)

        assertEquals(DiffLineKind.ADDED, hunkLines[4].kind)
        assertEquals(12, hunkLines[4].newLineNumber)

        assertEquals(DiffLineKind.CONTEXT, hunkLines[5].kind)
        assertEquals(12, hunkLines[5].oldLineNumber)
        assertEquals(13, hunkLines[5].newLineNumber)

        // Binary banner fallback
        val binaryParsed = DiffParser.parse(
            FileDiff(path = "assets/icon.png", binary = true, truncated = false, unifiedDiff = "")
        )
        assertTrue(binaryParsed.isBinary)
        assertNotNull(binaryParsed.bannerMessage)

        // Truncated banner fallback
        val truncatedParsed = DiffParser.parse(
            FileDiff(path = "big.json", binary = false, truncated = true, unifiedDiff = "@@ -1,1 +1,1 @@\n-a\n+b")
        )
        assertTrue(truncatedParsed.isTruncated)
        assertNotNull(truncatedParsed.bannerMessage)
        assertEquals(1, truncatedParsed.addedCount)
        assertEquals(1, truncatedParsed.removedCount)
    }

    @Test
    fun diffParserTreatsInHunkTripleDashAndTriplePlusAsRemovedAndAdded() {
        val rawDiff = """
            diff --git a/counter.sql b/counter.sql
            index 1111111..2222222 100644
            --- a/counter.sql
            +++ b/counter.sql
            @@ -5,3 +5,3 @@
             SELECT 1;
            --- comment
            +++ count
             SELECT 2;
        """.trimIndent()

        val parsed = DiffParser.parse(
            FileDiff(
                path = "counter.sql",
                binary = false,
                truncated = false,
                unifiedDiff = rawDiff,
            )
        )

        assertEquals(1, parsed.addedCount)
        assertEquals(1, parsed.removedCount)
        assertEquals(1, parsed.hunks.size)

        val hunkLines = parsed.hunks.first().lines
        assertEquals(5, hunkLines.size)
        assertEquals(DiffLineKind.HUNK_HEADER, hunkLines[0].kind)

        assertEquals(DiffLineKind.CONTEXT, hunkLines[1].kind)
        assertEquals(5, hunkLines[1].oldLineNumber)
        assertEquals(5, hunkLines[1].newLineNumber)

        assertEquals(DiffLineKind.REMOVED, hunkLines[2].kind)
        assertEquals("--- comment", hunkLines[2].text)
        assertEquals(6, hunkLines[2].oldLineNumber)
        assertNull(hunkLines[2].newLineNumber)

        assertEquals(DiffLineKind.ADDED, hunkLines[3].kind)
        assertEquals("+++ count", hunkLines[3].text)
        assertNull(hunkLines[3].oldLineNumber)
        assertEquals(6, hunkLines[3].newLineNumber)

        assertEquals(DiffLineKind.CONTEXT, hunkLines[4].kind)
        assertEquals(7, hunkLines[4].oldLineNumber)
        assertEquals(7, hunkLines[4].newLineNumber)
    }
}
