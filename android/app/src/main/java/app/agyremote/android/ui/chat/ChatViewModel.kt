package app.agyremote.android.ui.chat

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import app.agyremote.android.net.AcpCancelParams
import app.agyremote.android.net.AcpConfigSetParams
import app.agyremote.android.net.AcpEventKind
import app.agyremote.android.net.AcpPermissionRespondParams
import app.agyremote.android.net.AcpPromptParams
import app.agyremote.android.net.AcpQuestionRespondParams
import app.agyremote.android.net.AcpSwapRetryConfirmParams
import app.agyremote.android.net.ConfigOption
import app.agyremote.android.net.ConfigOptionChoice
import app.agyremote.android.net.ConfigOptionsPayload
import app.agyremote.android.net.ConnectionState
import app.agyremote.android.net.DesktopConversation
import app.agyremote.android.net.DesktopListParams
import app.agyremote.android.net.DesktopListResult
import app.agyremote.android.net.E2eeWebSocketClient
import app.agyremote.android.net.GitStatusParams
import app.agyremote.android.net.GitStatusResult
import app.agyremote.android.net.PermissionOption
import app.agyremote.android.net.PermissionRequestPayload
import app.agyremote.android.net.ProjectInfo
import app.agyremote.android.net.PromptAttachment
import app.agyremote.android.net.QuestionRequestPayload
import app.agyremote.android.net.ReplayParams
import app.agyremote.android.net.ReplayResult
import app.agyremote.android.net.RpcEvent
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.SessionCreateParams
import app.agyremote.android.net.SessionDeleteParams
import app.agyremote.android.net.SessionEvent
import app.agyremote.android.net.SessionRenameParams
import app.agyremote.android.net.SessionResult
import app.agyremote.android.net.SessionResumeParams
import app.agyremote.android.net.SessionStatus
import app.agyremote.android.net.SessionSummary
import app.agyremote.android.net.SessionsListResult
import app.agyremote.android.net.SwapNoticePayload
import app.agyremote.android.net.SwapSnapshot
import app.agyremote.android.net.SwapSnapshotResult
import app.agyremote.android.net.TextDeltaPayload
import app.agyremote.android.net.TitleUpdatedPayload
import app.agyremote.android.net.TurnErrorPayload
import app.agyremote.android.net.WorkspaceFilesSearchParams
import app.agyremote.android.net.WorkspaceFilesSearchResult
import app.agyremote.android.net.WorkspaceProjectsResult
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import java.util.concurrent.atomic.AtomicLong

/**
 * Narrow RPC transport abstraction consumed by [ChatViewModel] so JVM unit tests
 * can run deterministically without mocking OkHttp sockets.
 */
interface ChatRpcTransport {
    val events: SharedFlow<RpcEvent>
    val connectionState: StateFlow<ConnectionState>
    suspend fun rpc(method: String, params: JsonElement = JsonObject(emptyMap())): Result<JsonElement>
    fun trackThread(threadId: String, afterEventId: Long = 0L) = Unit
}

/**
 * Production [ChatRpcTransport] backed by [E2eeWebSocketClient].
 */
class E2eeChatRpcTransport(
    private val client: E2eeWebSocketClient,
) : ChatRpcTransport {
    override val events: SharedFlow<RpcEvent> get() = client.events
    override val connectionState: StateFlow<ConnectionState> get() = client.connectionState

    override suspend fun rpc(method: String, params: JsonElement): Result<JsonElement> {
        return client.rpc(method, params)
    }

    override fun trackThread(threadId: String, afterEventId: Long) {
        client.trackThread(threadId, afterEventId)
    }
}

sealed interface ComposerAttachment {
    data class Image(
        val name: String,
        val mimeType: String,
        val dataBase64: String,
        val previewUri: String? = null,
    ) : ComposerAttachment

    data class FileRef(
        val name: String,
        val path: String,
    ) : ComposerAttachment
}

data class InlineDiffData(
    val path: String,
    val oldText: String = "",
    val newText: String = "",
    val unifiedDiff: String = "",
)

enum class NoticeKind {
    INFO,
    SWAP,
    ERROR,
}

sealed interface TimelineItem {
    val id: String

    data class UserMessage(
        override val id: String,
        val text: String,
        val attachments: List<ComposerAttachment> = emptyList(),
        val isSteering: Boolean = false,
        val timestampMs: Long,
    ) : TimelineItem

    data class Thinking(
        override val id: String,
        val content: String,
        val isStreaming: Boolean,
        val startedAtMs: Long,
        val finishedAtMs: Long? = null,
    ) : TimelineItem

    data class ToolCall(
        override val id: String,
        val toolCallId: String,
        val title: String,
        val kind: String,
        val status: String,
        val argsPreview: String = "",
        val outputPreview: String = "",
        val inlineDiffs: List<InlineDiffData> = emptyList(),
        val startedAtMs: Long,
        val durationMs: Long? = null,
    ) : TimelineItem

    data class AssistantMarkdown(
        override val id: String,
        val markdown: String,
        val isStreaming: Boolean,
    ) : TimelineItem

    data class Notice(
        override val id: String,
        val kind: NoticeKind,
        val title: String,
        val message: String,
    ) : TimelineItem
}

data class PendingPermissionUi(
    val threadId: String,
    val requestId: String,
    val title: String,
    val kind: String,
    val commandOrTarget: String,
    val options: List<PermissionOption>,
)

data class QuestionOptionUi(
    val label: String,
    val value: String,
    val description: String = "",
)

data class PendingQuestionUi(
    val threadId: String,
    val requestId: String,
    val method: String,
    val message: String,
    val options: List<QuestionOptionUi>,
    val allowFreeText: Boolean = true,
)

data class PendingSwapConfirmUi(
    val threadId: String,
    val fromAccount: String,
    val toAccount: String,
    val handoff: String,
    val reason: String,
    val message: String,
)

data class SlashCommandUi(
    val name: String,
    val description: String = "",
    val inputHint: String = "",
)

data class ChatUiState(
    val connectionState: ConnectionState = ConnectionState.DISCONNECTED,
    val activeThread: SessionSummary? = null,
    val sessions: List<SessionSummary> = emptyList(),
    val desktopConversations: List<DesktopConversation> = emptyList(),
    val projects: List<ProjectInfo> = emptyList(),
    val activeProject: ProjectInfo? = null,
    val dirtyDiffAdded: Int = 0,
    val dirtyDiffRemoved: Int = 0,
    val dirtyFilesCount: Int = 0,
    val swapSnapshot: SwapSnapshot? = null,
    val activeAccountEmail: String = "",
    val activeAccountQuotaFraction: Float = 1f,
    val activeAccountIsPro: Boolean = true,
    val timelineItems: List<TimelineItem> = emptyList(),
    val isStreaming: Boolean = false,
    val composerText: String = "",
    val pendingAttachments: List<ComposerAttachment> = emptyList(),
    val pendingPermission: PendingPermissionUi? = null,
    val pendingQuestion: PendingQuestionUi? = null,
    val pendingSwapConfirm: PendingSwapConfirmUi? = null,
    val backgroundApprovalCount: Int = 0,
    val backgroundApprovalThreadIds: Set<String> = emptySet(),
    val modelOptions: List<ConfigOptionChoice> = defaultModelChoices(),
    val selectedModel: String = "",
    val effortOptions: List<ConfigOptionChoice> = defaultEffortChoices(),
    val selectedEffort: String = "medium",
    val modeOptions: List<ConfigOptionChoice> = defaultModeChoices(),
    val selectedMode: String = "accept_edits",
    val slashCommands: List<SlashCommandUi> = emptyList(),
    val workspaceFileResults: List<String> = emptyList(),
    val isSearchingFiles: Boolean = false,
    val isLoadingSession: Boolean = false,
    val errorMessage: String? = null,
)

private data class ThreadRuntimeState(
    val timeline: List<TimelineItem> = emptyList(),
    val isStreaming: Boolean = false,
    val isLoading: Boolean = false,
    val pendingPermission: PendingPermissionUi? = null,
    val pendingQuestion: PendingQuestionUi? = null,
    val pendingSwapConfirm: PendingSwapConfirmUi? = null,
    val configOptions: List<ConfigOption> = emptyList(),
    val selectedModel: String = "",
    val selectedEffort: String = "",
    val selectedMode: String = "",
    val slashCommands: List<SlashCommandUi> = emptyList(),
    val lastEventId: Long = 0L,
    val appliedEventIds: Set<Long> = emptySet(),
    val replayed: Boolean = false,
    val resumed: Boolean = false,
)

fun defaultModelChoices(): List<ConfigOptionChoice> = listOf(
    ConfigOptionChoice(value = "claude-sonnet-4", name = "Sonnet"),
    ConfigOptionChoice(value = "claude-opus-4", name = "Opus"),
    ConfigOptionChoice(value = "gemini-2.5-pro", name = "Gemini Pro"),
)

fun defaultEffortChoices(): List<ConfigOptionChoice> = listOf(
    ConfigOptionChoice(value = "low", name = "Low"),
    ConfigOptionChoice(value = "medium", name = "Medium"),
    ConfigOptionChoice(value = "high", name = "High"),
    ConfigOptionChoice(value = "extra", name = "Extra"),
    ConfigOptionChoice(value = "max", name = "Max"),
)

fun defaultModeChoices(): List<ConfigOptionChoice> = listOf(
    ConfigOptionChoice(value = "plan", name = "Plan"),
    ConfigOptionChoice(value = "accept_edits", name = "Accept Edits"),
    ConfigOptionChoice(value = "auto", name = "Auto"),
)

/**
 * Coordinates the streaming ACP workspace, session drawer, live account status,
 * approval cards, and composer actions.
 */
class ChatViewModel(
    private val transport: ChatRpcTransport,
    private val clockMs: () -> Long = System::currentTimeMillis,
) : ViewModel() {

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }
    private val itemSeq = AtomicLong(0L)
    private val threadStates = LinkedHashMap<String, ThreadRuntimeState>()

    private val _uiState = MutableStateFlow(ChatUiState(connectionState = transport.connectionState.value))
    val uiState: StateFlow<ChatUiState> = _uiState.asStateFlow()

    init {
        viewModelScope.launch {
            transport.connectionState.collect { connState ->
                _uiState.update { it.copy(connectionState = connState) }
                if (connState == ConnectionState.CONNECTED) {
                    refreshWorkspaceInternal()
                }
            }
        }
        viewModelScope.launch {
            transport.events.collect { rpcEvent ->
                handleRpcEvent(rpcEvent)
            }
        }
    }

    fun refreshWorkspace() {
        viewModelScope.launch {
            refreshWorkspaceInternal()
        }
    }

    private suspend fun refreshWorkspaceInternal() {
        transport.rpc(RpcMethod.SESSIONS_LIST)
            .onSuccess { elem ->
                runCatching { json.decodeFromJsonElement(SessionsListResult.serializer(), elem) }
                    .onSuccess { res -> applySessionsList(res.sessions) }
                    .onFailure { err ->
                        reportError("Oturum listesi okunamadı: ${err.message ?: "biçim hatası"}")
                    }
            }
            .onFailure { err ->
                reportError("Oturumlar listelenemedi: ${err.message ?: "bilinmeyen hata"}")
            }
        transport.rpc(RpcMethod.WORKSPACE_PROJECTS).onSuccess { elem ->
            runCatching { json.decodeFromJsonElement(WorkspaceProjectsResult.serializer(), elem) }.getOrNull()?.let { res ->
                _uiState.update { it.copy(projects = res.projects) }
                syncActiveProjectAndDiffCounts()
            }
        }
        refreshSwapSnapshotInternal()
        transport.rpc(
            RpcMethod.DESKTOP_LIST,
            json.encodeToJsonElement(DesktopListParams(limit = 30))
        ).onSuccess { elem ->
            runCatching { json.decodeFromJsonElement(DesktopListResult.serializer(), elem) }.getOrNull()?.let { res ->
                _uiState.update { it.copy(desktopConversations = res.conversations) }
            }
        }
        refreshActiveGitStatus()
    }

    private fun applySessionsList(sessions: List<SessionSummary>) {
        val currentActiveId = _uiState.value.activeThread?.threadId
        val nextActive = sessions.firstOrNull { it.threadId == currentActiveId } ?: sessions.firstOrNull()
        _uiState.update { state ->
            state.copy(
                sessions = sessions,
                activeThread = nextActive,
            )
        }
        if (nextActive != null && nextActive.threadId != currentActiveId) {
            selectSession(nextActive.threadId)
        } else {
            publishActiveThreadSnapshot()
        }
    }

    fun seedSessionsForTest(sessions: List<SessionSummary>, activeThreadId: String? = sessions.firstOrNull()?.threadId) {
        val active = sessions.firstOrNull { it.threadId == activeThreadId } ?: sessions.firstOrNull()
        _uiState.update {
            it.copy(
                sessions = sessions,
                activeThread = active,
            )
        }
        publishActiveThreadSnapshot()
    }

    fun createSession(
        projectPath: String,
        model: String = _uiState.value.selectedModel,
        effort: String = _uiState.value.selectedEffort,
        mode: String = _uiState.value.selectedMode,
    ) {
        viewModelScope.launch {
            val params = SessionCreateParams(
                projectPath = projectPath,
                model = model,
                effort = effort,
                mode = mode,
            )
            transport.rpc(RpcMethod.SESSIONS_CREATE, json.encodeToJsonElement(params))
                .onSuccess { elem ->
                    val created = runCatching {
                        json.decodeFromJsonElement(SessionResult.serializer(), elem).session
                    }.getOrNull() ?: return@onSuccess
                    transport.trackThread(created.threadId, 0L)
                    _uiState.update { cur ->
                        val updated = listOf(created) + cur.sessions.filterNot { it.threadId == created.threadId }
                        cur.copy(sessions = updated, activeThread = created)
                    }
                    threadStates.putIfAbsent(created.threadId, ThreadRuntimeState())
                    publishActiveThreadSnapshot()
                    refreshActiveGitStatus()
                }
                .onFailure { err ->
                    reportError(err.message ?: "Yeni oturum açılamadı")
                }
        }
    }

    fun selectSession(threadId: String) {
        val target = _uiState.value.sessions.firstOrNull { it.threadId == threadId } ?: return
        _uiState.update { it.copy(activeThread = target, errorMessage = null) }
        publishActiveThreadSnapshot()
        syncActiveProjectAndDiffCounts()

        val rt = threadStates.getOrPut(threadId) { ThreadRuntimeState() }
        if (rt.isLoading) return

        if (rt.timeline.isEmpty() && (!rt.replayed || !rt.resumed)) {
            updateThreadRuntime(threadId) { it.copy(isLoading = true) }
            publishActiveThreadSnapshot()

            viewModelScope.launch {
                var effectiveThreadId = threadId
                try {
                    if (!rt.replayed) {
                        val replayParams = ReplayParams(threadId = threadId, afterEventId = rt.lastEventId)
                        val replayResult = transport.rpc(RpcMethod.REPLAY, json.encodeToJsonElement(replayParams))
                        if (replayResult.isSuccess) {
                            val replayedEvents = replayResult.getOrNull()?.let { elem ->
                                runCatching {
                                    json.decodeFromJsonElement(ReplayResult.serializer(), elem)
                                }.getOrNull()?.events
                            }.orEmpty()
                            replayedEvents.forEach { applyAcpEvent(it) }
                            if (replayedEvents.isNotEmpty() || target.conversationId.isBlank()) {
                                updateThreadRuntime(threadId) { it.copy(replayed = true) }
                            }
                        } else if (target.conversationId.isBlank()) {
                            reportError(
                                "Oturum geçmişi yüklenemedi: ${replayResult.exceptionOrNull()?.message ?: "bilinmeyen hata"}"
                            )
                        }
                    }

                    val currentRt = threadStates[threadId]
                    val needsResume = target.conversationId.isNotBlank() &&
                        currentRt?.resumed != true &&
                        currentRt?.timeline.isNullOrEmpty()
                    if (needsResume) {
                        effectiveThreadId = resumeHistoricalSession(target)
                    }
                    refreshActiveGitStatus()
                } finally {
                    updateThreadRuntime(effectiveThreadId) { it.copy(isLoading = false) }
                    if (effectiveThreadId != threadId && threadStates.containsKey(threadId)) {
                        updateThreadRuntime(threadId) { it.copy(isLoading = false) }
                    }
                    publishActiveThreadSnapshot()
                }
            }
        } else {
            viewModelScope.launch { refreshActiveGitStatus() }
        }
    }

    private suspend fun resumeHistoricalSession(target: SessionSummary): String {
        val params = SessionResumeParams(
            conversationId = target.conversationId,
            projectPath = target.projectPath,
        )
        var resolvedThreadId = target.threadId
        transport.rpc(RpcMethod.SESSIONS_RESUME, json.encodeToJsonElement(params))
            .onSuccess { elem ->
                val resumed = runCatching {
                    json.decodeFromJsonElement(SessionResult.serializer(), elem).session
                }.getOrNull()
                if (resumed == null) {
                    reportError("Eski sohbet açılamadı: geçersiz sunucu yanıtı")
                    return@onSuccess
                }

                val oldId = target.threadId
                val newId = resumed.threadId
                resolvedThreadId = newId

                if (oldId != newId) {
                    val oldRt = threadStates.remove(oldId) ?: ThreadRuntimeState()
                    threadStates[newId] = oldRt.copy(isLoading = true)
                } else {
                    updateThreadRuntime(newId) { it.copy(isLoading = true) }
                }

                _uiState.update { cur ->
                    val replaced = cur.sessions.map { s ->
                        if (s.threadId == oldId || s.conversationId == target.conversationId) resumed else s
                    }
                    val nextActive = if (
                        cur.activeThread?.threadId == oldId ||
                        cur.activeThread?.conversationId == target.conversationId
                    ) {
                        resumed
                    } else {
                        cur.activeThread
                    }
                    cur.copy(sessions = replaced, activeThread = nextActive)
                }

                transport.trackThread(newId, 0L)

                val replayParams = ReplayParams(threadId = newId, afterEventId = 0L)
                transport.rpc(RpcMethod.REPLAY, json.encodeToJsonElement(replayParams))
                    .onSuccess { replayElem ->
                        val events = runCatching {
                            json.decodeFromJsonElement(ReplayResult.serializer(), replayElem).events
                        }.getOrNull().orEmpty()
                        events.forEach { ev ->
                            val normalized = if (ev.threadId.isBlank() || (oldId != newId && ev.threadId == oldId)) {
                                ev.copy(threadId = newId)
                            } else {
                                ev
                            }
                            applyAcpEvent(normalized, allowOutOfOrderBackfill = true)
                        }
                        val maxEventId = maxOf(
                            threadStates[newId]?.lastEventId ?: 0L,
                            events.maxOfOrNull { it.eventId } ?: 0L
                        )
                        updateThreadRuntime(newId) {
                            it.copy(lastEventId = maxEventId, replayed = true, resumed = true)
                        }
                        transport.trackThread(newId, maxEventId)
                    }
                    .onFailure { err ->
                        updateThreadRuntime(newId) { it.copy(replayed = false, resumed = true) }
                        reportError("Eski sohbet geçmişi yüklenemedi: ${err.message ?: "bilinmeyen hata"}")
                    }

                publishActiveThreadSnapshot()
                syncActiveProjectAndDiffCounts()
            }
            .onFailure { err ->
                updateThreadRuntime(target.threadId) { it.copy(replayed = false, resumed = false) }
                reportError("Eski sohbet açılamadı: ${err.message ?: "bilinmeyen hata"}")
            }
        return resolvedThreadId
    }

    fun renameSession(threadId: String, newTitle: String) {
        val trimmed = newTitle.trim()
        if (trimmed.isEmpty()) return
        viewModelScope.launch {
            val params = SessionRenameParams(threadId = threadId, title = trimmed)
            transport.rpc(RpcMethod.SESSIONS_RENAME, json.encodeToJsonElement(params))
                .onSuccess {
                    updateSessionSummary(threadId) { it.copy(title = trimmed) }
                }
                .onFailure { err ->
                    reportError(err.message ?: "Oturum yeniden adlandırılamadı")
                }
        }
    }

    fun deleteSession(threadId: String) {
        viewModelScope.launch {
            val params = SessionDeleteParams(threadId = threadId)
            transport.rpc(RpcMethod.SESSIONS_DELETE, json.encodeToJsonElement(params))
                .onSuccess {
                    threadStates.remove(threadId)
                    var nextToSelect: String? = null
                    _uiState.update { cur ->
                        val wasActive = cur.activeThread?.threadId == threadId
                        val remaining = cur.sessions.filterNot { it.threadId == threadId }
                        val nextActive = if (wasActive) {
                            remaining.firstOrNull()
                        } else {
                            cur.activeThread
                        }
                        if (wasActive && nextActive != null) {
                            nextToSelect = nextActive.threadId
                        }
                        cur.copy(sessions = remaining, activeThread = nextActive)
                    }
                    if (nextToSelect != null) {
                        selectSession(nextToSelect!!)
                    } else {
                        publishActiveThreadSnapshot()
                        syncActiveProjectAndDiffCounts()
                    }
                }
                .onFailure { err ->
                    reportError(err.message ?: "Oturum silinemedi")
                }
        }
    }

    fun updateComposerText(text: String) {
        _uiState.update { it.copy(composerText = text) }
    }

    fun attachImage(name: String, mimeType: String, dataBase64: String, previewUri: String? = null) {
        val decodedBytes = estimateBase64DecodedBytes(dataBase64)
        if (decodedBytes > MAX_IMAGE_ATTACHMENT_BYTES) {
            reportError("Görsel boyutu 10 MB sınırını aşıyor.")
            return
        }
        _uiState.update {
            it.copy(
                pendingAttachments = it.pendingAttachments + ComposerAttachment.Image(
                    name = name,
                    mimeType = mimeType,
                    dataBase64 = dataBase64,
                    previewUri = previewUri,
                )
            )
        }
    }

    fun attachFileRef(path: String) {
        val cleanPath = path.trim()
        if (cleanPath.isEmpty()) return
        val fileName = cleanPath.substringAfterLast('/').ifEmpty { cleanPath }
        _uiState.update { state ->
            val alreadyAttached = state.pendingAttachments.any {
                it is ComposerAttachment.FileRef && it.path == cleanPath
            }
            if (alreadyAttached) {
                state
            } else {
                state.copy(
                    pendingAttachments = state.pendingAttachments + ComposerAttachment.FileRef(
                        name = fileName,
                        path = cleanPath,
                    )
                )
            }
        }
    }

    fun removeAttachment(index: Int) {
        _uiState.update { state ->
            if (index !in state.pendingAttachments.indices) return@update state
            state.copy(
                pendingAttachments = state.pendingAttachments.filterIndexed { idx, _ -> idx != index }
            )
        }
    }

    fun searchWorkspaceFiles(query: String) {
        val projectPath = _uiState.value.activeThread?.projectPath?.takeIf { it.isNotBlank() }
            ?: _uiState.value.projects.firstOrNull()?.path
            ?: return

        viewModelScope.launch {
            _uiState.update { it.copy(isSearchingFiles = true) }
            val params = WorkspaceFilesSearchParams(projectPath = projectPath, query = query.trim(), limit = 40)
            transport.rpc(RpcMethod.WORKSPACE_FILES_SEARCH, json.encodeToJsonElement(params))
                .onSuccess { elem ->
                    val res = runCatching {
                        json.decodeFromJsonElement(WorkspaceFilesSearchResult.serializer(), elem)
                    }.getOrNull()
                    _uiState.update {
                        it.copy(
                            workspaceFileResults = res?.files ?: emptyList(),
                            isSearchingFiles = false,
                        )
                    }
                }
                .onFailure {
                    _uiState.update { it.copy(isSearchingFiles = false) }
                }
        }
    }

    fun sendPrompt(text: String = _uiState.value.composerText) {
        val active = _uiState.value.activeThread ?: run {
            reportError("Önce bir oturum seçin veya yeni oturum açın")
            return
        }
        val rt = threadStates[active.threadId]
        if (rt?.isStreaming == true) {
            steerTurn(text)
            return
        }
        dispatchPrompt(threadId = active.threadId, text = text, isSteering = false)
    }

    fun steerTurn(text: String) {
        val active = _uiState.value.activeThread ?: return
        dispatchPrompt(threadId = active.threadId, text = text, isSteering = true)
    }

    private fun dispatchPrompt(threadId: String, text: String, isSteering: Boolean) {
        val attachments = _uiState.value.pendingAttachments
        val trimmed = text.trim()
        if (trimmed.isEmpty() && attachments.isEmpty()) return

        val now = clockMs()
        val userItem = TimelineItem.UserMessage(
            id = nextItemId("user"),
            text = trimmed,
            attachments = attachments,
            isSteering = isSteering,
            timestampMs = now,
        )

        updateThreadRuntime(threadId) { rt ->
            rt.copy(
                timeline = rt.timeline + userItem,
                isStreaming = true,
            )
        }
        updateSessionSummary(threadId) { it.copy(status = SessionStatus.RUNNING) }
        _uiState.update { it.copy(composerText = "", pendingAttachments = emptyList()) }
        publishActiveThreadSnapshot()

        val rpcAttachments = attachments.map { att ->
            when (att) {
                is ComposerAttachment.Image -> PromptAttachment(
                    kind = "image",
                    name = att.name,
                    mimeType = att.mimeType,
                    dataBase64 = att.dataBase64,
                )
                is ComposerAttachment.FileRef -> PromptAttachment(
                    kind = "file_ref",
                    name = att.name,
                    path = att.path,
                )
            }
        }

        viewModelScope.launch {
            val params = AcpPromptParams(
                threadId = threadId,
                text = trimmed,
                attachments = rpcAttachments,
            )
            transport.rpc(RpcMethod.ACP_PROMPT, json.encodeToJsonElement(params))
                .onFailure { err ->
                    if (!isSteering) {
                        updateThreadRuntime(threadId) { it.copy(isStreaming = false) }
                        updateSessionSummary(threadId) { it.copy(status = SessionStatus.IDLE) }
                    }
                    reportError(err.message ?: "Mesaj gönderilemedi")
                    publishActiveThreadSnapshot()
                }
        }
    }

    fun cancelTurn() {
        val threadId = _uiState.value.activeThread?.threadId ?: return
        viewModelScope.launch {
            transport.rpc(RpcMethod.ACP_CANCEL, json.encodeToJsonElement(AcpCancelParams(threadId)))
                .onSuccess {
                    updateThreadRuntime(threadId) { rt ->
                        rt.copy(
                            timeline = finalizeStreamingItems(rt.timeline, clockMs()),
                            isStreaming = false,
                            pendingPermission = null,
                            pendingQuestion = null,
                            pendingSwapConfirm = null,
                        )
                    }
                    updateSessionSummary(threadId) { it.copy(status = SessionStatus.IDLE) }
                    publishActiveThreadSnapshot()
                }
                .onFailure { err ->
                    reportError(err.message ?: "İşlem durdurulamadı")
                }
        }
    }

    fun respondPermission(decision: String) {
        val activeId = _uiState.value.activeThread?.threadId ?: return
        val pending = threadStates[activeId]?.pendingPermission ?: return

        updateThreadRuntime(activeId) { it.copy(pendingPermission = null) }
        updateSessionSummary(activeId) { it.copy(status = SessionStatus.RUNNING) }
        publishActiveThreadSnapshot()

        viewModelScope.launch {
            val params = AcpPermissionRespondParams(
                threadId = activeId,
                requestId = pending.requestId,
                decision = decision,
            )
            transport.rpc(RpcMethod.ACP_PERMISSION_RESPOND, json.encodeToJsonElement(params))
                .onFailure { err ->
                    updateThreadRuntime(activeId) { rt ->
                        if (rt.pendingPermission == null) rt.copy(pendingPermission = pending) else rt
                    }
                    updateSessionSummary(activeId) { it.copy(status = SessionStatus.WAITING_PERMISSION) }
                    publishActiveThreadSnapshot()
                    reportError(err.message ?: "İzin yanıtı gönderilemedi")
                }
        }
    }

    fun respondQuestion(answerText: String, selectedValue: String? = null) {
        val activeId = _uiState.value.activeThread?.threadId ?: return
        val pending = threadStates[activeId]?.pendingQuestion ?: return
        val effective = (selectedValue ?: answerText).trim()
        if (effective.isEmpty()) return

        updateThreadRuntime(activeId) { it.copy(pendingQuestion = null) }
        updateSessionSummary(activeId) { it.copy(status = SessionStatus.RUNNING) }
        publishActiveThreadSnapshot()

        viewModelScope.launch {
            val params = AcpQuestionRespondParams(
                threadId = activeId,
                requestId = pending.requestId,
                answer = JsonPrimitive(effective),
            )
            transport.rpc(RpcMethod.ACP_QUESTION_RESPOND, json.encodeToJsonElement(params))
                .onFailure { err ->
                    updateThreadRuntime(activeId) { rt ->
                        if (rt.pendingQuestion == null) rt.copy(pendingQuestion = pending) else rt
                    }
                    updateSessionSummary(activeId) { it.copy(status = SessionStatus.WAITING_QUESTION) }
                    publishActiveThreadSnapshot()
                    reportError(err.message ?: "Yanıt gönderilemedi")
                }
        }
    }

    fun confirmSwapRetry(proceed: Boolean) {
        val activeId = _uiState.value.activeThread?.threadId ?: return
        val pending = threadStates[activeId]?.pendingSwapConfirm ?: return

        updateThreadRuntime(activeId) { rt ->
            rt.copy(
                pendingSwapConfirm = null,
                isStreaming = proceed,
            )
        }
        updateSessionSummary(activeId) {
            it.copy(status = if (proceed) SessionStatus.RUNNING else SessionStatus.IDLE)
        }
        publishActiveThreadSnapshot()

        viewModelScope.launch {
            val params = AcpSwapRetryConfirmParams(threadId = activeId, proceed = proceed)
            transport.rpc(RpcMethod.ACP_SWAP_RETRY_CONFIRM, json.encodeToJsonElement(params))
                .onFailure { err ->
                    updateThreadRuntime(activeId) { rt ->
                        if (rt.pendingSwapConfirm == null) {
                            rt.copy(pendingSwapConfirm = pending, isStreaming = false)
                        } else {
                            rt
                        }
                    }
                    updateSessionSummary(activeId) { it.copy(status = SessionStatus.WAITING_SWAP_CONFIRM) }
                    publishActiveThreadSnapshot()
                    reportError(err.message ?: "Hesap geçiş onayı gönderilemedi")
                }
        }
    }

    fun setModel(value: String) {
        setConfigOption("model", value) { rt -> rt.copy(selectedModel = value) }
    }

    fun setEffort(value: String) {
        setConfigOption("effort", value) { rt -> rt.copy(selectedEffort = value) }
    }

    fun setMode(value: String) {
        setConfigOption("mode", value) { rt -> rt.copy(selectedMode = value) }
    }

    private fun setConfigOption(
        categoryFallback: String,
        value: String,
        localMutator: (ThreadRuntimeState) -> ThreadRuntimeState,
    ) {
        val activeId = _uiState.value.activeThread?.threadId
        if (activeId == null) {
            _uiState.update {
                when (categoryFallback) {
                    "model" -> it.copy(selectedModel = value)
                    "effort" -> it.copy(selectedEffort = value)
                    else -> it.copy(selectedMode = value)
                }
            }
            return
        }

        val rt = threadStates[activeId] ?: ThreadRuntimeState()
        val optionId = resolveOptionId(rt.configOptions, categoryFallback)
        updateThreadRuntime(activeId, localMutator)
        publishActiveThreadSnapshot()

        viewModelScope.launch {
            val params = AcpConfigSetParams(
                threadId = activeId,
                optionId = optionId,
                value = value,
            )
            transport.rpc(RpcMethod.ACP_CONFIG_SET, json.encodeToJsonElement(params))
                .onFailure { err ->
                    reportError(err.message ?: "Ayar güncellenemedi")
                }
        }
    }

    fun dismissError() {
        _uiState.update { it.copy(errorMessage = null) }
    }

    private fun handleRpcEvent(event: RpcEvent) {
        when (event) {
            is RpcEvent.Acp -> applyAcpEvent(event.event)
            is RpcEvent.SwapUpdated -> applySwapSnapshot(event.snapshot)
            is RpcEvent.DesktopUpdate -> {
                viewModelScope.launch {
                    transport.rpc(
                        RpcMethod.DESKTOP_LIST,
                        json.encodeToJsonElement(DesktopListParams(limit = 30))
                    ).onSuccess { elem ->
                        runCatching {
                            json.decodeFromJsonElement(DesktopListResult.serializer(), elem)
                        }.getOrNull()?.let { res ->
                            _uiState.update { it.copy(desktopConversations = res.conversations) }
                        }
                    }
                }
            }
            is RpcEvent.Unknown -> Unit
        }
    }

    private fun applyAcpEvent(ev: SessionEvent, allowOutOfOrderBackfill: Boolean = false) {
        val threadId = ev.threadId
        if (threadId.isBlank()) return

        val existing = threadStates[threadId]
        if (existing != null && ev.eventId > 0L) {
            if (ev.eventId in existing.appliedEventIds) {
                return
            }
            if (!allowOutOfOrderBackfill && ev.eventId <= existing.lastEventId) {
                return
            }
        }
        updateThreadRuntime(threadId) {
            val nextApplied = if (ev.eventId > 0L) it.appliedEventIds + ev.eventId else it.appliedEventIds
            it.copy(
                lastEventId = maxOf(it.lastEventId, ev.eventId),
                appliedEventIds = nextApplied,
            )
        }
        transport.trackThread(threadId, maxOf(existing?.lastEventId ?: 0L, ev.eventId))

        val now = clockMs()
        when (ev.kind) {
            AcpEventKind.USER_MESSAGE -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull()
                val text = obj?.get("text")?.jsonPrimitive?.contentOrNull?.takeIf { it.isNotBlank() }
                    ?: obj?.get("delta")?.jsonPrimitive?.contentOrNull?.takeIf { it.isNotBlank() }
                    ?: extractDeltaText(ev.payload).takeIf { it.isNotBlank() }
                if (!text.isNullOrBlank()) {
                    val tsMs = runCatching { java.time.Instant.parse(ev.timestamp).toEpochMilli() }.getOrDefault(now)
                    updateThreadRuntime(threadId) { rt ->
                        val finalized = finalizeStreamingItems(rt.timeline, now)
                        val baseId = if (ev.eventId > 0L) "user-${ev.eventId}" else nextItemId("user")
                        val itemId = if (finalized.any { it.id == baseId }) nextItemId("user") else baseId
                        rt.copy(
                            timeline = finalized + TimelineItem.UserMessage(
                                id = itemId,
                                text = text,
                                timestampMs = tsMs,
                            ),
                            isStreaming = false,
                        )
                    }
                }
            }

            AcpEventKind.THOUGHT_DELTA -> {
                val delta = extractDeltaText(ev.payload)
                if (delta.isNotEmpty()) {
                    updateThreadRuntime(threadId) { rt ->
                        val items = rt.timeline.toMutableList()
                        val last = items.lastOrNull()
                        if (last is TimelineItem.Thinking && last.isStreaming) {
                            items[items.lastIndex] = last.copy(content = last.content + delta)
                        } else {
                            items += TimelineItem.Thinking(
                                id = nextItemId("think"),
                                content = delta,
                                isStreaming = true,
                                startedAtMs = now,
                            )
                        }
                        rt.copy(timeline = items, isStreaming = true)
                    }
                }
            }

            AcpEventKind.TOOL_CALL -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val toolCallId = obj["toolCallId"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val title = obj["title"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "Araç Çağrısı" }
                val kind = obj["kind"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { inferToolKind(title) }
                val status = obj["status"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "running" }
                val argsPreview = formatJsonPreview(obj["rawInput"] ?: obj["input"])
                val contentDiffs = extractInlineDiffs(obj["content"])
                val contentText = extractContentText(obj["content"])

                updateThreadRuntime(threadId) { rt ->
                    val items = closeStreamingThinking(rt.timeline, now).toMutableList()
                    val matchIdx = if (toolCallId.isNotEmpty()) {
                        items.indexOfLast { it is TimelineItem.ToolCall && it.toolCallId == toolCallId }
                    } else {
                        -1
                    }
                    if (matchIdx >= 0) {
                        val prev = items[matchIdx] as TimelineItem.ToolCall
                        items[matchIdx] = prev.copy(
                            title = title.ifBlank { prev.title },
                            kind = kind.ifBlank { prev.kind },
                            status = status,
                            argsPreview = argsPreview.ifBlank { prev.argsPreview },
                            outputPreview = contentText.ifBlank { prev.outputPreview },
                            inlineDiffs = (prev.inlineDiffs + contentDiffs).distinct(),
                        )
                    } else {
                        items += TimelineItem.ToolCall(
                            id = nextItemId("tool"),
                            toolCallId = toolCallId,
                            title = title,
                            kind = kind,
                            status = status,
                            argsPreview = argsPreview,
                            outputPreview = contentText,
                            inlineDiffs = contentDiffs,
                            startedAtMs = now,
                        )
                    }
                    rt.copy(timeline = items, isStreaming = true)
                }
            }

            AcpEventKind.TOOL_RESULT -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val toolCallId = obj["toolCallId"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val status = obj["status"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "completed" }
                val title = obj["title"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val outputPreview = formatJsonPreview(obj["rawOutput"] ?: obj["output"])
                    .ifBlank { extractContentText(obj["content"]) }
                val diffs = extractInlineDiffs(obj["content"])

                updateThreadRuntime(threadId) { rt ->
                    val items = rt.timeline.toMutableList()
                    val idx = if (toolCallId.isNotEmpty()) {
                        items.indexOfLast { it is TimelineItem.ToolCall && it.toolCallId == toolCallId }
                    } else {
                        items.indexOfLast { it is TimelineItem.ToolCall }
                    }
                    if (idx >= 0) {
                        val prev = items[idx] as TimelineItem.ToolCall
                        items[idx] = prev.copy(
                            title = title.ifBlank { prev.title },
                            status = status,
                            outputPreview = outputPreview.ifBlank { prev.outputPreview },
                            inlineDiffs = (prev.inlineDiffs + diffs).distinct(),
                            durationMs = (now - prev.startedAtMs).coerceAtLeast(0L),
                        )
                    } else {
                        items += TimelineItem.ToolCall(
                            id = nextItemId("tool"),
                            toolCallId = toolCallId,
                            title = title.ifBlank { "Araç Sonucu" },
                            kind = obj["kind"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "tool" },
                            status = status,
                            outputPreview = outputPreview,
                            inlineDiffs = diffs,
                            startedAtMs = now,
                            durationMs = 0L,
                        )
                    }
                    rt.copy(timeline = items)
                }
            }

            AcpEventKind.DIFF_INLINE -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val toolCallId = obj["toolCallId"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val diff = InlineDiffData(
                    path = obj["path"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "dosya" },
                    oldText = obj["oldText"]?.jsonPrimitive?.contentOrNull.orEmpty(),
                    newText = obj["newText"]?.jsonPrimitive?.contentOrNull.orEmpty(),
                    unifiedDiff = obj["unified_diff"]?.jsonPrimitive?.contentOrNull
                        ?: obj["unifiedDiff"]?.jsonPrimitive?.contentOrNull.orEmpty(),
                )
                updateThreadRuntime(threadId) { rt ->
                    val items = rt.timeline.toMutableList()
                    val idx = if (toolCallId.isNotEmpty()) {
                        items.indexOfLast { it is TimelineItem.ToolCall && it.toolCallId == toolCallId }
                    } else {
                        items.indexOfLast { it is TimelineItem.ToolCall }
                    }
                    if (idx >= 0) {
                        val prev = items[idx] as TimelineItem.ToolCall
                        items[idx] = prev.copy(inlineDiffs = (prev.inlineDiffs + diff).distinct())
                    } else {
                        items += TimelineItem.ToolCall(
                            id = nextItemId("diff"),
                            toolCallId = toolCallId,
                            title = "Düzenleme: ${diff.path}",
                            kind = "edit",
                            status = "completed",
                            inlineDiffs = listOf(diff),
                            startedAtMs = now,
                        )
                    }
                    rt.copy(timeline = items)
                }
            }

            AcpEventKind.TEXT_DELTA -> {
                val delta = extractDeltaText(ev.payload)
                if (delta.isNotEmpty()) {
                    updateThreadRuntime(threadId) { rt ->
                        val items = closeStreamingThinking(rt.timeline, now).toMutableList()
                        val last = items.lastOrNull()
                        if (last is TimelineItem.AssistantMarkdown && last.isStreaming) {
                            items[items.lastIndex] = last.copy(markdown = last.markdown + delta)
                        } else {
                            items += TimelineItem.AssistantMarkdown(
                                id = nextItemId("md"),
                                markdown = delta,
                                isStreaming = true,
                            )
                        }
                        rt.copy(timeline = items, isStreaming = true)
                    }
                }
            }

            AcpEventKind.TURN_DONE -> {
                updateThreadRuntime(threadId) { rt ->
                    rt.copy(
                        timeline = finalizeStreamingItems(rt.timeline, now),
                        isStreaming = false,
                        pendingPermission = null,
                        pendingQuestion = null,
                        pendingSwapConfirm = null,
                    )
                }
                updateSessionSummary(threadId) { it.copy(status = SessionStatus.IDLE) }
                if (threadId == _uiState.value.activeThread?.threadId) {
                    viewModelScope.launch { refreshActiveGitStatus() }
                }
            }

            AcpEventKind.TURN_ERROR -> {
                val payload = runCatching {
                    json.decodeFromJsonElement(TurnErrorPayload.serializer(), ev.payload)
                }.getOrNull()
                val rawError = runCatching {
                    ev.payload.jsonObject["error"]?.jsonPrimitive?.contentOrNull
                }.getOrNull()
                val msg = payload?.message?.takeIf { it.isNotBlank() }
                    ?: payload?.error?.takeIf { it.isNotBlank() }
                    ?: rawError?.takeIf { it.isNotBlank() }
                    ?: "Tur sırasında beklenmeyen hata"
                updateThreadRuntime(threadId) { rt ->
                    val items = finalizeStreamingItems(rt.timeline, now) + TimelineItem.Notice(
                        id = nextItemId("err"),
                        kind = NoticeKind.ERROR,
                        title = "Oturum Hatası",
                        message = msg,
                    )
                    rt.copy(
                        timeline = items,
                        isStreaming = false,
                        pendingPermission = null,
                        pendingQuestion = null,
                        pendingSwapConfirm = null,
                    )
                }
                updateSessionSummary(threadId) { it.copy(status = SessionStatus.IDLE) }
            }

            AcpEventKind.PERMISSION_REQUEST -> {
                val req = runCatching {
                    json.decodeFromJsonElement(PermissionRequestPayload.serializer(), ev.payload)
                }.getOrNull() ?: return
                val rawTarget = formatJsonPreview(req.toolCall.rawInput)
                val ui = PendingPermissionUi(
                    threadId = threadId,
                    requestId = req.requestId,
                    title = req.toolCall.title.ifBlank { "Araç İzni" },
                    kind = req.toolCall.kind.ifBlank { "bash" },
                    commandOrTarget = rawTarget,
                    options = req.options,
                )
                updateThreadRuntime(threadId) { it.copy(pendingPermission = ui) }
                updateSessionSummary(threadId) { it.copy(status = SessionStatus.WAITING_PERMISSION) }
            }

            AcpEventKind.QUESTION_REQUEST -> {
                val req = runCatching {
                    json.decodeFromJsonElement(QuestionRequestPayload.serializer(), ev.payload)
                }.getOrNull() ?: return
                val ui = PendingQuestionUi(
                    threadId = threadId,
                    requestId = req.requestId,
                    method = req.method,
                    message = req.message.ifBlank { "Ajan sizden yanıt bekliyor" },
                    options = extractQuestionOptions(req.options, req.requestedSchema),
                    allowFreeText = true,
                )
                updateThreadRuntime(threadId) { it.copy(pendingQuestion = ui) }
                updateSessionSummary(threadId) { it.copy(status = SessionStatus.WAITING_QUESTION) }
            }

            AcpEventKind.SWAP_RETRY_CONFIRM -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val toAccount = obj["to_account"]?.jsonPrimitive?.contentOrNull
                    ?: obj["account"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val fromAccount = obj["from_account"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val handoff = obj["handoff"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val reason = obj["reason"]?.jsonPrimitive?.contentOrNull.orEmpty()
                val message = obj["message"]?.jsonPrimitive?.contentOrNull.orEmpty()
                    .ifBlank { "Hesap kotası doldu. Yeni hesapla devam etmek ister misiniz?" }

                val ui = PendingSwapConfirmUi(
                    threadId = threadId,
                    fromAccount = fromAccount,
                    toAccount = toAccount,
                    handoff = handoff,
                    reason = reason,
                    message = message,
                )
                updateThreadRuntime(threadId) {
                    it.copy(
                        timeline = finalizeStreamingItems(it.timeline, now),
                        isStreaming = false,
                        pendingSwapConfirm = ui,
                    )
                }
                updateSessionSummary(threadId) { it.copy(status = SessionStatus.WAITING_SWAP_CONFIRM) }
            }

            AcpEventKind.SWAP_NOTICE -> {
                val notice = runCatching {
                    json.decodeFromJsonElement(SwapNoticePayload.serializer(), ev.payload)
                }.getOrNull() ?: return
                val targetAccount = notice.account.ifBlank { notice.fromAccount }
                val text = notice.message.ifBlank {
                    if (targetAccount.isNotBlank()) "Aktif hesap güncellendi: $targetAccount" else "Hesap değiştirildi"
                }
                updateThreadRuntime(threadId) { rt ->
                    rt.copy(
                        timeline = rt.timeline + TimelineItem.Notice(
                            id = nextItemId("swap"),
                            kind = NoticeKind.SWAP,
                            title = "Hesap Rotasyonu",
                            message = text,
                        )
                    )
                }
                if (notice.account.isNotBlank()) {
                    updateSessionSummary(threadId) { it.copy(boundAccount = notice.account) }
                }
                if (notice.status.equals("swapped", ignoreCase = true)) {
                    refreshSwapSnapshot()
                }
            }

            AcpEventKind.SLASH_COMMANDS -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val rawArr = obj["availableCommands"] ?: obj["commands"]
                val parsed = parseSlashCommands(rawArr)
                updateThreadRuntime(threadId) { it.copy(slashCommands = parsed) }
            }

            AcpEventKind.TITLE_UPDATED -> {
                val payload = runCatching {
                    json.decodeFromJsonElement(TitleUpdatedPayload.serializer(), ev.payload)
                }.getOrNull() ?: return
                if (payload.title.isNotBlank()) {
                    updateSessionSummary(threadId) { it.copy(title = payload.title) }
                }
            }

            AcpEventKind.CONFIG_OPTIONS -> {
                val obj = runCatching { ev.payload.jsonObject }.getOrNull() ?: JsonObject(emptyMap())
                val parsed = runCatching {
                    json.decodeFromJsonElement(ConfigOptionsPayload.serializer(), ev.payload)
                }.getOrNull()
                val options = parsed?.configOptions?.takeIf { it.isNotEmpty() }
                    ?: parsed?.configOptionsCamel?.takeIf { it.isNotEmpty() }
                    ?: parseConfigOptionsArray(obj["configOptions"] ?: obj["config_options"])
                val modeId = obj["currentModeId"]?.jsonPrimitive?.contentOrNull.orEmpty()

                updateThreadRuntime(threadId) { rt ->
                    var nextModel = rt.selectedModel
                    var nextEffort = rt.selectedEffort
                    var nextMode = modeId.ifBlank { rt.selectedMode }
                    options.forEach { opt ->
                        if (opt.currentValue.isNotBlank()) {
                            when (classifyConfigOption(opt)) {
                                "model" -> nextModel = opt.currentValue
                                "effort" -> nextEffort = opt.currentValue
                                "mode" -> nextMode = opt.currentValue
                            }
                        }
                    }
                    rt.copy(
                        configOptions = if (options.isNotEmpty()) options else rt.configOptions,
                        selectedModel = nextModel,
                        selectedEffort = nextEffort,
                        selectedMode = nextMode,
                    )
                }
            }
        }

        publishActiveThreadSnapshot()
    }

    fun refreshSwapSnapshot() {
        viewModelScope.launch {
            refreshSwapSnapshotInternal()
        }
    }

    private suspend fun refreshSwapSnapshotInternal() {
        transport.rpc(RpcMethod.SWAP_SNAPSHOT).onSuccess { elem ->
            val snap = runCatching {
                json.decodeFromJsonElement(SwapSnapshotResult.serializer(), elem).snapshot
            }.getOrElse {
                runCatching { json.decodeFromJsonElement(SwapSnapshot.serializer(), elem) }.getOrNull()
            }
            if (snap != null) {
                applySwapSnapshot(snap)
            }
        }
    }

    private fun applySwapSnapshot(snapshot: SwapSnapshot) {
        val allAccounts = snapshot.proAccounts + snapshot.freeAccounts
        val activeAcc = allAccounts.firstOrNull { it.active || it.email == snapshot.activeEmail }
        val minQuota = activeAcc?.groups
            ?.flatMap { it.buckets }
            ?.minOfOrNull { it.remainingFraction.toFloat() }
            ?: 1f

        _uiState.update {
            it.copy(
                swapSnapshot = snapshot,
                activeAccountEmail = activeAcc?.maskedEmail?.ifBlank { activeAcc.email } ?: snapshot.activeEmail,
                activeAccountQuotaFraction = minQuota.coerceIn(0f, 1f),
                activeAccountIsPro = activeAcc?.isPro ?: true,
            )
        }
    }

    private suspend fun refreshActiveGitStatus() {
        val projectPath = _uiState.value.activeThread?.projectPath?.takeIf { it.isNotBlank() }
            ?: _uiState.value.activeProject?.path
            ?: return
        transport.rpc(
            RpcMethod.GIT_STATUS,
            json.encodeToJsonElement(GitStatusParams(projectPath))
        ).onSuccess { elem ->
            val res = runCatching {
                json.decodeFromJsonElement(GitStatusResult.serializer(), elem)
            }.getOrNull() ?: return@onSuccess
            val added = res.files.sumOf { it.added }
            val removed = res.files.sumOf { it.removed }
            _uiState.update {
                it.copy(
                    dirtyDiffAdded = added,
                    dirtyDiffRemoved = removed,
                    dirtyFilesCount = res.files.size,
                )
            }
        }
    }

    private fun syncActiveProjectAndDiffCounts() {
        _uiState.update { state ->
            val activePath = state.activeThread?.projectPath
            val matched = state.projects.firstOrNull { it.path == activePath } ?: state.projects.firstOrNull()
            state.copy(
                activeProject = matched,
                dirtyDiffAdded = matched?.addedLines ?: state.dirtyDiffAdded,
                dirtyDiffRemoved = matched?.removedLines ?: state.dirtyDiffRemoved,
                dirtyFilesCount = matched?.dirtyFiles ?: state.dirtyFilesCount,
            )
        }
    }

    private fun publishActiveThreadSnapshot() {
        _uiState.update { state ->
            val activeId = state.activeThread?.threadId
            val rt = if (activeId != null) threadStates[activeId] ?: ThreadRuntimeState() else ThreadRuntimeState()

            val bgWaitingIds = buildSet {
                state.sessions.forEach { sess ->
                    if (sess.threadId != activeId && (
                            sess.status == SessionStatus.WAITING_PERMISSION ||
                                sess.status == SessionStatus.WAITING_QUESTION ||
                                sess.status == SessionStatus.WAITING_SWAP_CONFIRM
                            )
                    ) {
                        add(sess.threadId)
                    }
                }
                threadStates.forEach { (tid, tr) ->
                    if (tid != activeId && (tr.pendingPermission != null || tr.pendingQuestion != null || tr.pendingSwapConfirm != null)) {
                        add(tid)
                    }
                }
            }

            val modelOpt = rt.configOptions.firstOrNull { classifyConfigOption(it) == "model" }
            val effortOpt = rt.configOptions.firstOrNull { classifyConfigOption(it) == "effort" }
            val modeOpt = rt.configOptions.firstOrNull { classifyConfigOption(it) == "mode" }

            state.copy(
                timelineItems = rt.timeline,
                isStreaming = rt.isStreaming,
                isLoadingSession = rt.isLoading,
                pendingPermission = rt.pendingPermission,
                pendingQuestion = rt.pendingQuestion,
                pendingSwapConfirm = rt.pendingSwapConfirm,
                backgroundApprovalCount = bgWaitingIds.size,
                backgroundApprovalThreadIds = bgWaitingIds,
                modelOptions = modelOpt?.options?.takeIf { it.isNotEmpty() } ?: defaultModelChoices(),
                selectedModel = rt.selectedModel.ifBlank { modelOpt?.currentValue ?: state.activeThread?.model.orEmpty() },
                effortOptions = effortOpt?.options?.takeIf { it.isNotEmpty() } ?: defaultEffortChoices(),
                selectedEffort = rt.selectedEffort.ifBlank {
                    effortOpt?.currentValue ?: state.activeThread?.effort?.ifBlank { "medium" } ?: "medium"
                },
                modeOptions = modeOpt?.options?.takeIf { it.isNotEmpty() } ?: defaultModeChoices(),
                selectedMode = rt.selectedMode.ifBlank {
                    modeOpt?.currentValue ?: state.activeThread?.mode?.ifBlank { "accept_edits" } ?: "accept_edits"
                },
                slashCommands = rt.slashCommands,
            )
        }
    }

    private fun updateThreadRuntime(threadId: String, transform: (ThreadRuntimeState) -> ThreadRuntimeState) {
        val current = threadStates[threadId] ?: ThreadRuntimeState()
        threadStates[threadId] = transform(current)
    }

    private fun updateSessionSummary(threadId: String, transform: (SessionSummary) -> SessionSummary) {
        _uiState.update { state ->
            val updatedList = state.sessions.map { if (it.threadId == threadId) transform(it) else it }
            val updatedActive = if (state.activeThread?.threadId == threadId) {
                transform(state.activeThread)
            } else {
                state.activeThread
            }
            state.copy(sessions = updatedList, activeThread = updatedActive)
        }
    }

    fun reportError(message: String) {
        _uiState.update { it.copy(errorMessage = message) }
    }

    private fun estimateBase64DecodedBytes(dataBase64: String): Long {
        var nonWs = 0L
        var last1 = '\u0000'
        var last2 = '\u0000'
        for (ch in dataBase64) {
            if (!ch.isWhitespace()) {
                nonWs++
                last2 = last1
                last1 = ch
            }
        }
        val padding = if (last1 == '=') (if (last2 == '=') 2L else 1L) else 0L
        return ((nonWs * 3L) / 4L - padding).coerceAtLeast(0L)
    }

    private companion object {
        const val MAX_IMAGE_ATTACHMENT_BYTES = 10 * 1024 * 1024
    }

    private fun nextItemId(prefix: String): String = "$prefix-${itemSeq.incrementAndGet()}"

    private fun closeStreamingThinking(items: List<TimelineItem>, nowMs: Long): List<TimelineItem> {
        return items.map { item ->
            if (item is TimelineItem.Thinking && item.isStreaming) {
                item.copy(isStreaming = false, finishedAtMs = nowMs)
            } else {
                item
            }
        }
    }

    private fun finalizeStreamingItems(items: List<TimelineItem>, nowMs: Long): List<TimelineItem> {
        return items.map { item ->
            when (item) {
                is TimelineItem.Thinking -> if (item.isStreaming) {
                    item.copy(isStreaming = false, finishedAtMs = nowMs)
                } else {
                    item
                }
                is TimelineItem.AssistantMarkdown -> if (item.isStreaming) {
                    item.copy(isStreaming = false)
                } else {
                    item
                }
                is TimelineItem.ToolCall -> if (
                    item.status == "running" ||
                    item.status == "pending" ||
                    item.status == "in_progress"
                ) {
                    item.copy(status = "completed", durationMs = item.durationMs ?: (nowMs - item.startedAtMs).coerceAtLeast(0L))
                } else {
                    item
                }
                else -> item
            }
        }
    }

    private fun extractDeltaText(payload: JsonElement): String {
        val parsed = runCatching {
            json.decodeFromJsonElement(TextDeltaPayload.serializer(), payload)
        }.getOrNull()
        if (parsed != null) {
            if (parsed.delta.isNotEmpty()) return parsed.delta
            if (parsed.text.isNotEmpty()) return parsed.text
        }
        val obj = runCatching { payload.jsonObject }.getOrNull() ?: return ""
        return obj["delta"]?.jsonPrimitive?.contentOrNull
            ?: obj["text"]?.jsonPrimitive?.contentOrNull
            ?: ""
    }

    private fun extractInlineDiffs(contentElem: JsonElement?): List<InlineDiffData> {
        if (contentElem !is JsonArray) return emptyList()
        return contentElem.mapNotNull { elem ->
            val obj = runCatching { elem.jsonObject }.getOrNull() ?: return@mapNotNull null
            if (obj["type"]?.jsonPrimitive?.contentOrNull != "diff") return@mapNotNull null
            InlineDiffData(
                path = obj["path"]?.jsonPrimitive?.contentOrNull.orEmpty().ifBlank { "dosya" },
                oldText = obj["oldText"]?.jsonPrimitive?.contentOrNull.orEmpty(),
                newText = obj["newText"]?.jsonPrimitive?.contentOrNull.orEmpty(),
                unifiedDiff = obj["unified_diff"]?.jsonPrimitive?.contentOrNull.orEmpty(),
            )
        }
    }

    private fun extractContentText(contentElem: JsonElement?): String {
        if (contentElem == null) return ""
        return when (contentElem) {
            is JsonPrimitive -> contentElem.contentOrNull.orEmpty()
            is JsonObject -> contentElem["text"]?.jsonPrimitive?.contentOrNull
                ?: contentElem["content"]?.let { extractContentText(it) }.orEmpty()
            is JsonArray -> contentElem.mapNotNull { elem ->
                val obj = runCatching { elem.jsonObject }.getOrNull() ?: return@mapNotNull null
                when (obj["type"]?.jsonPrimitive?.contentOrNull) {
                    "diff" -> null
                    "content" -> extractContentText(obj["content"])
                    else -> obj["text"]?.jsonPrimitive?.contentOrNull
                }
            }.joinToString("\n").trim()
        }
    }

    private fun formatJsonPreview(elem: JsonElement?): String {
        if (elem == null) return ""
        return when (elem) {
            is JsonPrimitive -> elem.contentOrNull.orEmpty()
            is JsonObject -> {
                if (elem.isEmpty()) return ""
                elem["command"]?.jsonPrimitive?.contentOrNull?.let { return it }
                elem["path"]?.jsonPrimitive?.contentOrNull?.let { return it }
                elem.entries.joinToString(", ") { (k, v) ->
                    val valStr = if (v is JsonPrimitive) v.contentOrNull.orEmpty() else v.toString()
                    "$k: $valStr"
                }
            }
            else -> elem.toString()
        }.trim()
    }

    private fun inferToolKind(title: String): String {
        val lower = title.lowercase()
        return when {
            lower.contains("bash") || lower.contains("command") || lower.contains("run") -> "bash"
            lower.contains("edit") || lower.contains("düzenle") -> "edit"
            lower.contains("write") || lower.contains("oluştur") -> "write"
            lower.contains("read") || lower.contains("oku") -> "read"
            lower.contains("search") || lower.contains("grep") || lower.contains("ara") -> "search"
            lower.contains("mcp") -> "mcp"
            else -> "tool"
        }
    }

    private fun extractQuestionOptions(optionsElem: JsonElement?, schemaElem: JsonElement?): List<QuestionOptionUi> {
        val fromOptions = runCatching {
            optionsElem?.jsonArray?.mapNotNull { item ->
                when (item) {
                    is JsonPrimitive -> item.contentOrNull?.let { QuestionOptionUi(label = it, value = it) }
                    is JsonObject -> {
                        val label = item["label"]?.jsonPrimitive?.contentOrNull
                            ?: item["name"]?.jsonPrimitive?.contentOrNull
                            ?: item["value"]?.jsonPrimitive?.contentOrNull
                            ?: return@mapNotNull null
                        val value = item["value"]?.jsonPrimitive?.contentOrNull
                            ?: item["id"]?.jsonPrimitive?.contentOrNull
                            ?: label
                        val desc = item["description"]?.jsonPrimitive?.contentOrNull.orEmpty()
                        QuestionOptionUi(label = label, value = value, description = desc)
                    }
                    else -> null
                }
            }
        }.getOrNull().orEmpty()
        if (fromOptions.isNotEmpty()) return fromOptions

        val props = runCatching { schemaElem?.jsonObject?.get("properties")?.jsonObject }.getOrNull() ?: return emptyList()
        for ((_, propVal) in props) {
            val propObj = runCatching { propVal.jsonObject }.getOrNull() ?: continue
            val enumArr = propObj["enum"] as? JsonArray ?: continue
            val parsed = enumArr.mapNotNull { el ->
                el.jsonPrimitive.contentOrNull?.let { QuestionOptionUi(label = it, value = it) }
            }
            if (parsed.isNotEmpty()) return parsed
        }
        return emptyList()
    }

    private fun parseSlashCommands(rawArr: JsonElement?): List<SlashCommandUi> {
        if (rawArr !is JsonArray) return emptyList()
        return rawArr.mapNotNull { elem ->
            val obj = runCatching { elem.jsonObject }.getOrNull() ?: return@mapNotNull null
            val rawName = obj["name"]?.jsonPrimitive?.contentOrNull.orEmpty().trim()
            if (rawName.isEmpty()) return@mapNotNull null
            val normalizedName = if (rawName.startsWith("/")) rawName else "/$rawName"
            val desc = obj["description"]?.jsonPrimitive?.contentOrNull.orEmpty()
            val hint = obj["input"]?.let { inp ->
                runCatching { inp.jsonObject["hint"]?.jsonPrimitive?.contentOrNull }.getOrNull()
            }.orEmpty()
            SlashCommandUi(name = normalizedName, description = desc, inputHint = hint)
        }
    }

    private fun parseConfigOptionsArray(rawArr: JsonElement?): List<ConfigOption> {
        if (rawArr !is JsonArray) return emptyList()
        return rawArr.mapNotNull { elem ->
            runCatching { json.decodeFromJsonElement(ConfigOption.serializer(), elem) }.getOrNull()
        }
    }

    private fun classifyConfigOption(opt: ConfigOption): String {
        val cat = opt.category.lowercase()
        val id = opt.id.lowercase()
        return when {
            cat == "model" || id == "model" || id.contains("model") -> "model"
            cat == "thought_level" || cat == "reasoning_effort" || cat == "effort" ||
                id.contains("effort") || id.contains("thinking") || id.contains("thought") -> "effort"
            cat == "mode" || id == "mode" || id.contains("mode") -> "mode"
            else -> cat.ifBlank { id }
        }
    }

    private fun resolveOptionId(options: List<ConfigOption>, category: String): String {
        return options.firstOrNull { classifyConfigOption(it) == category }?.id ?: category
    }
}
