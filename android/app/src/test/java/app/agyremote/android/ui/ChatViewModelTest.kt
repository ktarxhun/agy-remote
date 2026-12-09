package app.agyremote.android.ui

import app.agyremote.android.net.AcpEventKind
import app.agyremote.android.net.ConnectionState
import app.agyremote.android.net.PermissionDecision
import app.agyremote.android.net.RpcEvent
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.SessionEvent
import app.agyremote.android.net.SessionStatus
import app.agyremote.android.net.SessionSummary
import app.agyremote.android.ui.chat.ChatRpcTransport
import app.agyremote.android.ui.chat.ChatViewModel
import app.agyremote.android.ui.chat.ComposerAttachment
import app.agyremote.android.ui.chat.NoticeKind
import app.agyremote.android.ui.chat.TimelineItem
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
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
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
class ChatViewModelTest {

    private val testDispatcher = UnconfinedTestDispatcher()

    private class FakeChatRpcTransport : ChatRpcTransport {
        private val _events = MutableSharedFlow<RpcEvent>(extraBufferCapacity = 64)
        override val events: SharedFlow<RpcEvent> = _events.asSharedFlow()

        private val _connectionState = MutableStateFlow(ConnectionState.CONNECTED)
        override val connectionState: StateFlow<ConnectionState> = _connectionState.asStateFlow()

        data class RecordedCall(val method: String, val params: JsonElement)

        val recordedCalls = mutableListOf<RecordedCall>()
        val trackedThreads = mutableMapOf<String, Long>()
        var rpcHandler: (String, JsonElement) -> Result<JsonElement> = { _, _ ->
            Result.success(buildJsonObject { put("ok", true) })
        }

        override suspend fun rpc(method: String, params: JsonElement): Result<JsonElement> {
            recordedCalls += RecordedCall(method, params)
            return rpcHandler(method, params)
        }

        override fun trackThread(threadId: String, afterEventId: Long) {
            trackedThreads[threadId] = afterEventId
        }

        fun emitAcp(
            threadId: String,
            eventId: Long,
            kind: String,
            payload: JsonElement,
            sessionId: String = "conv-1"
        ) {
            _events.tryEmit(
                RpcEvent.Acp(
                    SessionEvent(
                        eventId = eventId,
                        sessionId = sessionId,
                        threadId = threadId,
                        timestamp = "2026-12-08T20:00:00Z",
                        kind = kind,
                        payload = payload
                    )
                )
            )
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
    fun streamingEventsAccumulateThinkingToolCallsAndMarkdown() = runTest {
        val transport = FakeChatRpcTransport()
        var nowMs = 1_000L
        val vm = ChatViewModel(transport = transport, clockMs = { nowMs })

        val thread = SessionSummary(
            threadId = "thr-1",
            conversationId = "conv-1",
            projectPath = "/workspace/agy-remote",
            title = "Auth Düzeltmesi",
            status = SessionStatus.IDLE
        )
        vm.seedSessionsForTest(listOf(thread), activeThreadId = "thr-1")

        transport.emitAcp(
            threadId = "thr-1",
            eventId = 1L,
            kind = AcpEventKind.THOUGHT_DELTA,
            payload = buildJsonObject { put("delta", "Dosyaları inceliyorum. ") }
        )
        nowMs = 2_200L
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 2L,
            kind = AcpEventKind.THOUGHT_DELTA,
            payload = buildJsonObject { put("delta", "Sorunu buldum.") }
        )

        assertTrue(vm.uiState.value.isStreaming)
        val thinkingWhileStreaming = vm.uiState.value.timelineItems.filterIsInstance<TimelineItem.Thinking>().single()
        assertEquals("Dosyaları inceliyorum. Sorunu buldum.", thinkingWhileStreaming.content)
        assertTrue(thinkingWhileStreaming.isStreaming)

        nowMs = 3_000L
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 3L,
            kind = AcpEventKind.TOOL_CALL,
            payload = buildJsonObject {
                put("toolCallId", "tc-1")
                put("title", "auth.go düzenle")
                put("kind", "edit")
                put("status", "running")
            }
        )

        nowMs = 3_500L
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 4L,
            kind = AcpEventKind.DIFF_INLINE,
            payload = buildJsonObject {
                put("toolCallId", "tc-1")
                put("path", "daemon/auth.go")
                put("oldText", "return false")
                put("newText", "return true")
            }
        )

        nowMs = 4_000L
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 5L,
            kind = AcpEventKind.TEXT_DELTA,
            payload = buildJsonObject { put("delta", "## Çözüm\n") }
        )
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 6L,
            kind = AcpEventKind.TEXT_DELTA,
            payload = buildJsonObject { put("delta", "```go\nreturn true\n```") }
        )

        transport.emitAcp(
            threadId = "thr-1",
            eventId = 7L,
            kind = AcpEventKind.TURN_DONE,
            payload = buildJsonObject { put("stop_reason", "end_turn") }
        )

        val state = vm.uiState.value
        assertFalse(state.isStreaming)

        val thinking = state.timelineItems.filterIsInstance<TimelineItem.Thinking>().single()
        assertFalse(thinking.isStreaming)

        val toolCall = state.timelineItems.filterIsInstance<TimelineItem.ToolCall>().single()
        assertEquals("tc-1", toolCall.toolCallId)
        assertEquals("edit", toolCall.kind)
        assertEquals(1, toolCall.inlineDiffs.size)
        assertEquals("daemon/auth.go", toolCall.inlineDiffs.first().path)
        assertEquals("return true", toolCall.inlineDiffs.first().newText)

        val markdown = state.timelineItems.filterIsInstance<TimelineItem.AssistantMarkdown>().single()
        assertFalse(markdown.isStreaming)
        assertTrue(markdown.markdown.contains("## Çözüm"))
        assertTrue(markdown.markdown.contains("return true"))
    }

    @Test
    fun permissionRequestAndSwapConfirmPinAboveComposerAndClearOnAction() = runTest {
        val transport = FakeChatRpcTransport()
        val vm = ChatViewModel(transport = transport)

        val active = SessionSummary(threadId = "thr-1", title = "Ana Oturum", status = SessionStatus.RUNNING)
        val background = SessionSummary(threadId = "thr-2", title = "Arka Oturum", status = SessionStatus.RUNNING)
        vm.seedSessionsForTest(listOf(active, background), activeThreadId = "thr-1")

        transport.emitAcp(
            threadId = "thr-1",
            eventId = 10L,
            kind = AcpEventKind.PERMISSION_REQUEST,
            payload = buildJsonObject {
                put("request_id", "perm-42")
                put("tool_call", buildJsonObject {
                    put("toolCallId", "tc-bash")
                    put("title", "go test ./...")
                    put("kind", "bash")
                })
                put("options", buildJsonArray {
                    add(buildJsonObject {
                        put("optionId", PermissionDecision.ALLOW_ONCE)
                        put("name", "Bir Kez İzin Ver")
                        put("kind", "allow_once")
                    })
                    add(buildJsonObject {
                        put("optionId", PermissionDecision.DENY)
                        put("name", "Reddet")
                        put("kind", "reject_once")
                    })
                })
            }
        )

        val perm = vm.uiState.value.pendingPermission
        assertNotNull(perm)
        assertEquals("perm-42", perm?.requestId)
        assertEquals("go test ./...", perm?.title)
        assertEquals(0, vm.uiState.value.backgroundApprovalCount)

        // Background thread receives a permission request -> drawer badge increments
        transport.emitAcp(
            threadId = "thr-2",
            eventId = 11L,
            kind = AcpEventKind.PERMISSION_REQUEST,
            payload = buildJsonObject {
                put("request_id", "perm-bg-1")
                put("tool_call", buildJsonObject {
                    put("toolCallId", "tc-rm")
                    put("title", "git status")
                    put("kind", "bash")
                })
            }
        )
        assertEquals(1, vm.uiState.value.backgroundApprovalCount)

        // Respond to active permission -> sends RPC and clears card
        vm.respondPermission(PermissionDecision.ALLOW_ONCE)
        assertNull(vm.uiState.value.pendingPermission)
        val permCall = transport.recordedCalls.last { it.method == RpcMethod.ACP_PERMISSION_RESPOND }
        assertEquals("thr-1", permCall.params.jsonObject["thread_id"]?.jsonPrimitive?.content)
        assertEquals("perm-42", permCall.params.jsonObject["request_id"]?.jsonPrimitive?.content)
        assertEquals(PermissionDecision.ALLOW_ONCE, permCall.params.jsonObject["decision"]?.jsonPrimitive?.content)

        // Feed swap_retry_confirm -> pins card, confirmSwapRetry(true) sends RPC and clears card
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 12L,
            kind = AcpEventKind.SWAP_RETRY_CONFIRM,
            payload = buildJsonObject {
                put("account", "pro2@example.com")
                put("handoff", "summary")
                put("message", "Kota doldu, yeni hesapla devam edilsin mi?")
            }
        )
        val swapCard = vm.uiState.value.pendingSwapConfirm
        assertNotNull(swapCard)
        assertEquals("pro2@example.com", swapCard?.toAccount)

        vm.confirmSwapRetry(proceed = true)
        assertNull(vm.uiState.value.pendingSwapConfirm)
        val swapCall = transport.recordedCalls.last { it.method == RpcMethod.ACP_SWAP_RETRY_CONFIRM }
        assertEquals("thr-1", swapCall.params.jsonObject["thread_id"]?.jsonPrimitive?.content)
        assertEquals("true", swapCall.params.jsonObject["proceed"]?.jsonPrimitive?.content)
    }

    @Test
    fun sendingPromptWhileRunningTriggersSteering() = runTest {
        val transport = FakeChatRpcTransport()
        val vm = ChatViewModel(transport = transport)
        val thread = SessionSummary(threadId = "thr-1", title = "Akış Oturumu", status = SessionStatus.RUNNING)
        vm.seedSessionsForTest(listOf(thread), activeThreadId = "thr-1")

        // Put thread into streaming state via thought_delta
        transport.emitAcp(
            threadId = "thr-1",
            eventId = 1L,
            kind = AcpEventKind.THOUGHT_DELTA,
            payload = buildJsonObject { put("delta", "Analiz sürüyor...") }
        )
        assertTrue(vm.uiState.value.isStreaming)

        vm.attachFileRef("android/app/MainActivity.kt")
        vm.sendPrompt("Testleri de çalıştır")

        val promptCalls = transport.recordedCalls.filter { it.method == RpcMethod.ACP_PROMPT }
        assertEquals(1, promptCalls.size)
        val paramsObj = promptCalls.single().params.jsonObject
        assertEquals("thr-1", paramsObj["thread_id"]?.jsonPrimitive?.content)
        assertEquals("Testleri de çalıştır", paramsObj["text"]?.jsonPrimitive?.content)

        val userMessages = vm.uiState.value.timelineItems.filterIsInstance<TimelineItem.UserMessage>()
        assertEquals(1, userMessages.size)
        assertTrue(userMessages.single().isSteering)
        assertEquals(1, userMessages.single().attachments.size)
        assertTrue(userMessages.single().attachments.single() is ComposerAttachment.FileRef)
        assertTrue(vm.uiState.value.pendingAttachments.isEmpty())
    }

    @Test
    fun attachImageRejectsPayloadsOver10MbAndReportsError() = runTest {
        val transport = FakeChatRpcTransport()
        val vm = ChatViewModel(transport = transport)

        // ~10.5 MB decoded (exceeds 10 * 1024 * 1024 = 10,485,760 bytes)
        val oversizedBase64 = "A".repeat(14_000_000)
        vm.attachImage(name = "huge.png", mimeType = "image/png", dataBase64 = oversizedBase64)

        assertTrue(vm.uiState.value.pendingAttachments.isEmpty())
        assertEquals("Görsel boyutu 10 MB sınırını aşıyor.", vm.uiState.value.errorMessage)

        vm.dismissError()
        vm.attachImage(name = "ok.png", mimeType = "image/png", dataBase64 = "AAAA")
        assertEquals(1, vm.uiState.value.pendingAttachments.size)
        assertNull(vm.uiState.value.errorMessage)
    }

    @Test
    fun selectSessionResumesHistoricalSessionWhenReplayIsEmpty() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, _ ->
            when (method) {
                RpcMethod.REPLAY -> Result.success(buildJsonObject {
                    put("events", buildJsonArray { })
                })
                RpcMethod.SESSIONS_RESUME -> Result.success(buildJsonObject {
                    put("session", buildJsonObject {
                        put("thread_id", "thr-resumed-1")
                        put("conversation_id", "conv-hist-1")
                        put("project_path", "/workspace/agy-remote")
                        put("title", "Eski Oturum")
                        put("status", SessionStatus.IDLE)
                    })
                })
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val current = SessionSummary(
            threadId = "thr-current",
            projectPath = "/workspace/agy-remote",
            title = "Güncel",
            status = SessionStatus.IDLE,
        )
        val historical = SessionSummary(
            threadId = "conv-hist-1",
            conversationId = "conv-hist-1",
            projectPath = "/workspace/agy-remote",
            title = "Eski Oturum",
            status = SessionStatus.IDLE,
        )
        vm.seedSessionsForTest(listOf(current, historical), activeThreadId = "thr-current")

        vm.selectSession("conv-hist-1")

        val resumeCall = transport.recordedCalls.lastOrNull { it.method == RpcMethod.SESSIONS_RESUME }
        assertNotNull(resumeCall)
        assertEquals("conv-hist-1", resumeCall?.params?.jsonObject?.get("conversation_id")?.jsonPrimitive?.content)
        assertEquals("/workspace/agy-remote", resumeCall?.params?.jsonObject?.get("project_path")?.jsonPrimitive?.content)
        assertEquals("thr-resumed-1", vm.uiState.value.activeThread?.threadId)
        assertTrue(transport.trackedThreads.containsKey("thr-resumed-1"))
    }

    @Test
    fun turnErrorParsesDaemonErrorField() = runTest {
        val transport = FakeChatRpcTransport()
        val vm = ChatViewModel(transport = transport)
        val thread = SessionSummary(threadId = "thr-1", title = "Hata Testi", status = SessionStatus.RUNNING)
        vm.seedSessionsForTest(listOf(thread), activeThreadId = "thr-1")

        transport.emitAcp(
            threadId = "thr-1",
            eventId = 1L,
            kind = AcpEventKind.TURN_ERROR,
            payload = buildJsonObject { put("error", "worker crashed: exit status 1") }
        )

        val errNotice = vm.uiState.value.timelineItems.filterIsInstance<TimelineItem.Notice>().single()
        assertEquals(NoticeKind.ERROR, errNotice.kind)
        assertEquals("worker crashed: exit status 1", errNotice.message)
        assertFalse(vm.uiState.value.isStreaming)
    }

    @Test
    fun permissionFailureRestoresPendingCardAndReportsError() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, _ ->
            if (method == RpcMethod.ACP_PERMISSION_RESPOND) {
                Result.failure(RuntimeException("network timeout"))
            } else {
                Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val thread = SessionSummary(threadId = "thr-1", title = "İzin Testi", status = SessionStatus.RUNNING)
        vm.seedSessionsForTest(listOf(thread), activeThreadId = "thr-1")

        transport.emitAcp(
            threadId = "thr-1",
            eventId = 1L,
            kind = AcpEventKind.PERMISSION_REQUEST,
            payload = buildJsonObject {
                put("request_id", "perm-fail-1")
                put("tool_call", buildJsonObject {
                    put("toolCallId", "tc-1")
                    put("title", "rm -rf build")
                    put("kind", "bash")
                })
            }
        )
        assertNotNull(vm.uiState.value.pendingPermission)

        vm.respondPermission(PermissionDecision.ALLOW_ONCE)

        assertNotNull(vm.uiState.value.pendingPermission)
        assertEquals("perm-fail-1", vm.uiState.value.pendingPermission?.requestId)
        assertEquals(SessionStatus.WAITING_PERMISSION, vm.uiState.value.activeThread?.status)
        assertEquals("network timeout", vm.uiState.value.errorMessage)
    }

    @Test
    fun turnDoneClearsStalePermissionCardDuringReplay() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, _ ->
            when (method) {
                RpcMethod.REPLAY -> Result.success(buildJsonObject {
                    put("events", buildJsonArray {
                        add(buildJsonObject {
                            put("event_id", 1L)
                            put("session_id", "conv-1")
                            put("thread_id", "thr-hist")
                            put("kind", AcpEventKind.PERMISSION_REQUEST)
                            put("payload", buildJsonObject {
                                put("request_id", "perm-old")
                                put("tool_call", buildJsonObject {
                                    put("toolCallId", "tc-old")
                                    put("title", "go test ./...")
                                    put("kind", "bash")
                                })
                            })
                        })
                        add(buildJsonObject {
                            put("event_id", 2L)
                            put("session_id", "conv-1")
                            put("thread_id", "thr-hist")
                            put("kind", AcpEventKind.TURN_DONE)
                            put("payload", buildJsonObject { put("stop_reason", "end_turn") })
                        })
                    })
                })
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val other = SessionSummary(threadId = "thr-other", title = "Diğer", status = SessionStatus.IDLE)
        val hist = SessionSummary(threadId = "thr-hist", conversationId = "conv-1", title = "Geçmiş", status = SessionStatus.IDLE)
        vm.seedSessionsForTest(listOf(other, hist), activeThreadId = "thr-other")

        vm.selectSession("thr-hist")

        assertNull(vm.uiState.value.pendingPermission)
        assertNull(vm.uiState.value.pendingQuestion)
        assertNull(vm.uiState.value.pendingSwapConfirm)
        assertEquals(0, vm.uiState.value.backgroundApprovalCount)
        assertFalse(vm.uiState.value.isStreaming)
        assertEquals(SessionStatus.IDLE, vm.uiState.value.activeThread?.status)
    }

    @Test
    fun swapNoticeSwappedTriggersBackupSwapSnapshotRefresh() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, _ ->
            when (method) {
                RpcMethod.SWAP_SNAPSHOT -> Result.success(buildJsonObject {
                    put("snapshot", buildJsonObject {
                        put("active_email", "pro2@example.com")
                    })
                })
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val session = SessionSummary(threadId = "thr-swap", title = "Swap", status = SessionStatus.RUNNING)
        vm.seedSessionsForTest(listOf(session), activeThreadId = "thr-swap")
        transport.recordedCalls.clear()

        transport.emitAcp(
            threadId = "thr-swap",
            eventId = 10L,
            kind = AcpEventKind.SWAP_NOTICE,
            payload = buildJsonObject {
                put("status", "swapped")
                put("account", "pro2@example.com")
            }
        )

        assertTrue(transport.recordedCalls.any { it.method == RpcMethod.SWAP_SNAPSHOT })
        assertEquals("pro2@example.com", vm.uiState.value.swapSnapshot?.activeEmail)
    }

    @Test
    fun selectSessionResumesHistoricalSessionAndReplaysEventsIntoTimeline() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, params ->
            when (method) {
                RpcMethod.REPLAY -> {
                    val tid = params.jsonObject["thread_id"]?.jsonPrimitive?.content
                    if (tid == "conv-hist-2") {
                        Result.success(buildJsonObject { put("events", buildJsonArray { }) })
                    } else if (tid == "thr-hist-resumed-2") {
                        Result.success(buildJsonObject {
                            put("events", buildJsonArray {
                                add(buildJsonObject {
                                    put("event_id", 1L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:00Z")
                                    put("kind", AcpEventKind.USER_MESSAGE)
                                    put("payload", buildJsonObject { put("text", "Merhaba gecmis") })
                                })
                                add(buildJsonObject {
                                    put("event_id", 2L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:01Z")
                                    put("kind", AcpEventKind.THOUGHT_DELTA)
                                    put("payload", buildJsonObject { put("delta", "Inceliyorum") })
                                })
                                add(buildJsonObject {
                                    put("event_id", 3L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:02Z")
                                    put("kind", AcpEventKind.TOOL_CALL)
                                    put("payload", buildJsonObject {
                                        put("toolCallId", "tc-h1")
                                        put("title", "Dosya oku")
                                        put("kind", "read")
                                        put("status", "running")
                                    })
                                })
                                add(buildJsonObject {
                                    put("event_id", 4L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:03Z")
                                    put("kind", AcpEventKind.TOOL_RESULT)
                                    put("payload", buildJsonObject {
                                        put("toolCallId", "tc-h1")
                                        put("status", "completed")
                                        put("output", "ok")
                                    })
                                })
                                add(buildJsonObject {
                                    put("event_id", 5L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:04Z")
                                    put("kind", AcpEventKind.TEXT_DELTA)
                                    put("payload", buildJsonObject { put("delta", "Tamamlandi") })
                                })
                                add(buildJsonObject {
                                    put("event_id", 6L)
                                    put("session_id", "conv-hist-2")
                                    put("thread_id", "thr-hist-resumed-2")
                                    put("timestamp", "2026-12-08T19:00:05Z")
                                    put("kind", AcpEventKind.TURN_DONE)
                                    put("payload", buildJsonObject { put("stop_reason", "end_turn") })
                                })
                            })
                        })
                    } else {
                        Result.success(buildJsonObject { put("events", buildJsonArray { }) })
                    }
                }
                RpcMethod.SESSIONS_RESUME -> Result.success(buildJsonObject {
                    put("session", buildJsonObject {
                        put("thread_id", "thr-hist-resumed-2")
                        put("conversation_id", "conv-hist-2")
                        put("project_path", "/workspace/agy-remote")
                        put("title", "Tarihsel Oturum")
                        put("status", SessionStatus.IDLE)
                    })
                })
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val current = SessionSummary(threadId = "thr-cur", title = "Guncel", status = SessionStatus.IDLE)
        val historical = SessionSummary(
            threadId = "conv-hist-2",
            conversationId = "conv-hist-2",
            projectPath = "/workspace/agy-remote",
            title = "Tarihsel Oturum",
            status = SessionStatus.IDLE
        )
        vm.seedSessionsForTest(listOf(current, historical), activeThreadId = "thr-cur")

        vm.selectSession("conv-hist-2")

        val resumeIdx = transport.recordedCalls.indexOfFirst { it.method == RpcMethod.SESSIONS_RESUME }
        val replayResumedIdx = transport.recordedCalls.indexOfFirst {
            it.method == RpcMethod.REPLAY &&
                it.params.jsonObject["thread_id"]?.jsonPrimitive?.content == "thr-hist-resumed-2"
        }
        assertTrue("sessions.resume must be called", resumeIdx >= 0)
        assertTrue("replay on resumed threadId must be called after sessions.resume", replayResumedIdx > resumeIdx)
        assertEquals(0L, transport.recordedCalls[replayResumedIdx].params.jsonObject["after_event_id"]?.jsonPrimitive?.long)

        val state = vm.uiState.value
        assertFalse(state.isLoadingSession)
        assertFalse(state.isStreaming)
        assertEquals("thr-hist-resumed-2", state.activeThread?.threadId)
        assertEquals(6L, transport.trackedThreads["thr-hist-resumed-2"])

        assertEquals(4, state.timelineItems.size)
        val userMsg = state.timelineItems[0] as TimelineItem.UserMessage
        assertEquals("Merhaba gecmis", userMsg.text)
        val thinking = state.timelineItems[1] as TimelineItem.Thinking
        assertEquals("Inceliyorum", thinking.content)
        assertFalse(thinking.isStreaming)
        val tool = state.timelineItems[2] as TimelineItem.ToolCall
        assertEquals("tc-h1", tool.toolCallId)
        assertEquals("completed", tool.status)
        val md = state.timelineItems[3] as TimelineItem.AssistantMarkdown
        assertEquals("Tamamlandi", md.markdown)
        assertFalse(md.isStreaming)
    }

    @Test
    fun selectSessionFailureOnResumeSurfacesErrorAndAllowsRetry() = runTest {
        val transport = FakeChatRpcTransport()
        var failResume = true
        transport.rpcHandler = { method, params ->
            when (method) {
                RpcMethod.REPLAY -> {
                    val tid = params.jsonObject["thread_id"]?.jsonPrimitive?.content
                    if (tid == "thr-retry-ok") {
                        Result.success(buildJsonObject {
                            put("events", buildJsonArray {
                                add(buildJsonObject {
                                    put("event_id", 1L)
                                    put("session_id", "conv-hist-retry")
                                    put("thread_id", "thr-retry-ok")
                                    put("timestamp", "2026-12-08T19:00:00Z")
                                    put("kind", AcpEventKind.USER_MESSAGE)
                                    put("payload", buildJsonObject { put("text", "Tekrar deneme mesaji") })
                                })
                            })
                        })
                    } else {
                        Result.success(buildJsonObject { put("events", buildJsonArray { }) })
                    }
                }
                RpcMethod.SESSIONS_RESUME -> {
                    if (failResume) {
                        Result.failure(RuntimeException("daemon busy"))
                    } else {
                        Result.success(buildJsonObject {
                            put("session", buildJsonObject {
                                put("thread_id", "thr-retry-ok")
                                put("conversation_id", "conv-hist-retry")
                                put("project_path", "/workspace/agy-remote")
                                put("title", "Retry Oturum")
                                put("status", SessionStatus.IDLE)
                            })
                        })
                    }
                }
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val historical = SessionSummary(
            threadId = "conv-hist-retry",
            conversationId = "conv-hist-retry",
            projectPath = "/workspace/agy-remote",
            title = "Retry Oturum",
            status = SessionStatus.IDLE
        )
        vm.seedSessionsForTest(listOf(historical), activeThreadId = "conv-hist-retry")

        // First tap fails
        vm.selectSession("conv-hist-retry")
        assertFalse(vm.uiState.value.isLoadingSession)
        assertTrue(vm.uiState.value.errorMessage?.contains("daemon busy") == true)
        assertTrue(vm.uiState.value.timelineItems.isEmpty())

        // Second tap on same active thread retries and succeeds
        failResume = false
        vm.selectSession("conv-hist-retry")
        assertNull(vm.uiState.value.errorMessage)
        assertFalse(vm.uiState.value.isLoadingSession)
        assertEquals("thr-retry-ok", vm.uiState.value.activeThread?.threadId)
        val userMsg = vm.uiState.value.timelineItems.filterIsInstance<TimelineItem.UserMessage>().single()
        assertEquals("Tekrar deneme mesaji", userMsg.text)
    }

    @Test
    fun selectSessionAppliesHistoricalReplayEvenIfLiveHigherEventArrivedFirst() = runTest {
        val transport = FakeChatRpcTransport()
        transport.rpcHandler = { method, params ->
            when (method) {
                RpcMethod.REPLAY -> {
                    val tid = params.jsonObject["thread_id"]?.jsonPrimitive?.content
                    if (tid == "conv-race-1") {
                        val afterId = params.jsonObject["after_event_id"]?.jsonPrimitive?.long ?: 0L
                        val resumedAlready = transport.recordedCalls.any { it.method == RpcMethod.SESSIONS_RESUME }
                        if (!resumedAlready) {
                            Result.success(buildJsonObject { put("events", buildJsonArray { }) })
                        } else {
                            assertEquals(0L, afterId)
                            Result.success(buildJsonObject {
                                put("events", buildJsonArray {
                                    add(buildJsonObject {
                                        put("event_id", 1L)
                                        put("session_id", "conv-race-1")
                                        put("thread_id", "conv-race-1")
                                        put("timestamp", "2026-12-08T19:00:00Z")
                                        put("kind", AcpEventKind.USER_MESSAGE)
                                        put("payload", buildJsonObject { put("text", "Eski soru") })
                                    })
                                    add(buildJsonObject {
                                        put("event_id", 2L)
                                        put("session_id", "conv-race-1")
                                        put("thread_id", "conv-race-1")
                                        put("timestamp", "2026-12-08T19:00:01Z")
                                        put("kind", AcpEventKind.TEXT_DELTA)
                                        put("payload", buildJsonObject { put("delta", "Eski cevap") })
                                    })
                                    add(buildJsonObject {
                                        put("event_id", 3L)
                                        put("session_id", "conv-race-1")
                                        put("thread_id", "conv-race-1")
                                        put("timestamp", "2026-12-08T19:00:02Z")
                                        put("kind", AcpEventKind.TURN_DONE)
                                        put("payload", buildJsonObject { put("stop_reason", "history_replay") })
                                    })
                                    add(buildJsonObject {
                                        put("event_id", 4L)
                                        put("session_id", "conv-race-1")
                                        put("thread_id", "conv-race-1")
                                        put("timestamp", "2026-12-08T19:00:03Z")
                                        put("kind", AcpEventKind.CONFIG_OPTIONS)
                                        put("payload", buildJsonObject { put("config_options", buildJsonArray { }) })
                                    })
                                })
                            })
                        }
                    } else {
                        Result.success(buildJsonObject { put("events", buildJsonArray { }) })
                    }
                }
                RpcMethod.SESSIONS_RESUME -> {
                    // Simulate live push event_id=4 arriving BEFORE sessions.resume RPC response completes.
                    transport.emitAcp(
                        threadId = "conv-race-1",
                        eventId = 4L,
                        kind = AcpEventKind.CONFIG_OPTIONS,
                        payload = buildJsonObject { put("config_options", buildJsonArray { }) },
                    )
                    Result.success(buildJsonObject {
                        put("session", buildJsonObject {
                            put("thread_id", "conv-race-1")
                            put("conversation_id", "conv-race-1")
                            put("project_path", "/workspace/agy-remote")
                            put("title", "Race Oturum")
                            put("status", SessionStatus.IDLE)
                        })
                    })
                }
                else -> Result.success(buildJsonObject { put("ok", true) })
            }
        }

        val vm = ChatViewModel(transport = transport)
        val other = SessionSummary(threadId = "thr-other", title = "Diger", status = SessionStatus.IDLE)
        val historical = SessionSummary(
            threadId = "conv-race-1",
            conversationId = "conv-race-1",
            projectPath = "/workspace/agy-remote",
            title = "Race Oturum",
            status = SessionStatus.IDLE,
        )
        vm.seedSessionsForTest(listOf(other, historical), activeThreadId = "thr-other")

        vm.selectSession("conv-race-1")

        val state = vm.uiState.value
        assertFalse(state.isLoadingSession)
        assertEquals(2, state.timelineItems.size)
        assertEquals("Eski soru", (state.timelineItems[0] as TimelineItem.UserMessage).text)
        assertEquals("Eski cevap", (state.timelineItems[1] as TimelineItem.AssistantMarkdown).markdown)
        assertEquals(4L, transport.trackedThreads["conv-race-1"])
    }
}
