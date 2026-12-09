package app.agyremote.android.net

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

object RpcMethod {
    const val SESSIONS_LIST = "sessions.list"
    const val SESSIONS_CREATE = "sessions.create"
    const val SESSIONS_RESUME = "sessions.resume"
    const val SESSIONS_RENAME = "sessions.rename"
    const val SESSIONS_DELETE = "sessions.delete"
    const val ACP_PROMPT = "acp.prompt"
    const val ACP_CANCEL = "acp.cancel"
    const val ACP_PERMISSION_RESPOND = "acp.permission.respond"
    const val ACP_QUESTION_RESPOND = "acp.question.respond"
    const val ACP_CONFIG_SET = "acp.config.set"
    const val ACP_SWAP_RETRY_CONFIRM = "acp.swap_retry.confirm"
    const val REPLAY = "replay"

    const val SWAP_SNAPSHOT = "swap.snapshot"
    const val SWAP_REFRESH = "swap.refresh"
    const val SWAP_SWITCH = "swap.switch"
    const val SWAP_NEXT = "swap.next"

    const val WORKSPACE_PROJECTS = "workspace.projects"
    const val WORKSPACE_FILES_SEARCH = "workspace.files.search"
    const val GIT_STATUS = "git.status"
    const val GIT_DIFF = "git.diff"

    const val DESKTOP_LIST = "desktop.list"
    const val DESKTOP_TRANSCRIPT = "desktop.transcript"
}

object AcpEventKind {
    const val USER_MESSAGE = "user_message"
    const val TEXT_DELTA = "text_delta"
    const val THOUGHT_DELTA = "thought_delta"
    const val TOOL_CALL = "tool_call"
    const val TOOL_RESULT = "tool_result"
    const val DIFF_INLINE = "diff_inline"
    const val PERMISSION_REQUEST = "permission_request"
    const val QUESTION_REQUEST = "question_request"
    const val TURN_DONE = "turn_done"
    const val TURN_ERROR = "turn_error"
    const val SWAP_NOTICE = "swap_notice"
    const val SWAP_RETRY_CONFIRM = "swap_retry_confirm"
    const val SLASH_COMMANDS = "slash_commands"
    const val TITLE_UPDATED = "title_updated"
    const val CONFIG_OPTIONS = "config_options"
}

object SessionStatus {
    const val IDLE = "idle"
    const val RUNNING = "running"
    const val WAITING_PERMISSION = "waiting_permission"
    const val WAITING_QUESTION = "waiting_question"
    const val WAITING_SWAP_CONFIRM = "waiting_swap_confirm"
    const val CLOSED = "closed"
}

object PermissionDecision {
    const val ALLOW_ONCE = "allow_once"
    const val ALLOW_SESSION = "allow_session"
    const val DENY = "deny"
}

@Serializable
data class RpcRequest(
    val type: String = "request",
    val id: String,
    val method: String,
    val params: JsonElement = JsonObject(emptyMap())
)

@Serializable
data class RpcError(
    val code: String,
    val message: String
)

class RpcCallException(
    val code: String,
    override val message: String
) : Exception("$code: $message")

@Serializable
data class RpcResponse(
    val type: String = "response",
    val id: String,
    val result: JsonElement? = null,
    val error: RpcError? = null
)

@Serializable
data class PushEventEnvelope(
    val type: String = "event",
    val name: String,
    val event: JsonElement
)

@Serializable
data class SessionEvent(
    @SerialName("event_id") val eventId: Long,
    @SerialName("session_id") val sessionId: String = "",
    @SerialName("thread_id") val threadId: String,
    val timestamp: String = "",
    val kind: String,
    val payload: JsonElement = JsonObject(emptyMap())
)

sealed interface RpcEvent {
    data class Acp(val event: SessionEvent) : RpcEvent
    data class DesktopUpdate(val update: DesktopUpdateEvent) : RpcEvent
    data class SwapUpdated(val snapshot: SwapSnapshot) : RpcEvent
    data class Unknown(val name: String, val raw: JsonElement) : RpcEvent
}

// -----------------------------------------------------------------------------
// Sessions & ACP RPC Models
// -----------------------------------------------------------------------------

@Serializable
data class SessionSummary(
    @SerialName("thread_id") val threadId: String,
    @SerialName("conversation_id") val conversationId: String = "",
    @SerialName("project_path") val projectPath: String = "",
    val title: String = "",
    val status: String = SessionStatus.IDLE,
    @SerialName("bound_account") val boundAccount: String = "",
    val model: String = "",
    val effort: String = "",
    val mode: String = "",
    @SerialName("updated_at") val updatedAt: String = ""
)

@Serializable
data class SessionsListResult(
    val sessions: List<SessionSummary> = emptyList()
)

@Serializable
data class SessionCreateParams(
    @SerialName("project_path") val projectPath: String,
    val model: String = "",
    val effort: String = "",
    val mode: String = ""
)

@Serializable
data class SessionResumeParams(
    @SerialName("conversation_id") val conversationId: String,
    @SerialName("project_path") val projectPath: String
)

@Serializable
data class SessionRenameParams(
    @SerialName("thread_id") val threadId: String,
    val title: String
)

@Serializable
data class SessionDeleteParams(
    @SerialName("thread_id") val threadId: String
)

@Serializable
data class SessionResult(
    val session: SessionSummary
)

@Serializable
data class OkResult(
    val ok: Boolean = true
)

@Serializable
data class PromptAttachment(
    val kind: String = "",
    val name: String = "",
    @SerialName("mime_type") val mimeType: String = "",
    val path: String = "",
    val data: String = "",
    @SerialName("data_base64") val dataBase64: String = ""
)

@Serializable
data class AcpPromptParams(
    @SerialName("thread_id") val threadId: String,
    val text: String = "",
    val attachments: List<PromptAttachment> = emptyList()
)

@Serializable
data class AcpCancelParams(
    @SerialName("thread_id") val threadId: String
)

@Serializable
data class AcpPermissionRespondParams(
    @SerialName("thread_id") val threadId: String,
    @SerialName("request_id") val requestId: String,
    val decision: String
)

@Serializable
data class AcpQuestionRespondParams(
    @SerialName("thread_id") val threadId: String,
    @SerialName("request_id") val requestId: String,
    val answer: JsonElement
)

@Serializable
data class AcpConfigSetParams(
    @SerialName("thread_id") val threadId: String,
    @SerialName("option_id") val optionId: String,
    val value: String
)

@Serializable
data class AcpSwapRetryConfirmParams(
    @SerialName("thread_id") val threadId: String,
    val proceed: Boolean
)

@Serializable
data class ReplayParams(
    @SerialName("thread_id") val threadId: String,
    @SerialName("after_event_id") val afterEventId: Long
)

@Serializable
data class ReplayResult(
    val events: List<SessionEvent> = emptyList()
)

// -----------------------------------------------------------------------------
// Typed ACP Event Payloads
// -----------------------------------------------------------------------------

@Serializable
data class TextDeltaPayload(
    val delta: String = "",
    val text: String = ""
)

@Serializable
data class ConfigOptionChoice(
    val value: String,
    val name: String = "",
    val description: String = ""
)

@Serializable
data class ConfigOption(
    val id: String,
    val name: String = "",
    val description: String = "",
    val category: String = "",
    val type: String = "",
    val currentValue: String = "",
    val options: List<ConfigOptionChoice> = emptyList()
)

@Serializable
data class ConfigOptionsPayload(
    @SerialName("config_options") val configOptions: List<ConfigOption> = emptyList(),
    val configOptionsCamel: List<ConfigOption> = emptyList()
)

@Serializable
data class PermissionOption(
    val optionId: String,
    val name: String = "",
    val kind: String = ""
)

@Serializable
data class PermissionToolCall(
    val toolCallId: String = "",
    val title: String = "",
    val kind: String = "",
    val status: String = "",
    val rawInput: JsonElement? = null,
    val content: JsonElement? = null,
    val locations: JsonElement? = null
)

@Serializable
data class PermissionRequestPayload(
    @SerialName("request_id") val requestId: String,
    @SerialName("tool_call") val toolCall: PermissionToolCall = PermissionToolCall(),
    val options: List<PermissionOption> = emptyList()
)

@Serializable
data class QuestionRequestPayload(
    @SerialName("request_id") val requestId: String,
    val method: String = "",
    val message: String = "",
    @SerialName("requested_schema") val requestedSchema: JsonElement? = null,
    val options: JsonElement? = null
)

@Serializable
data class SwapNoticePayload(
    val status: String = "",
    val reason: String = "",
    @SerialName("from_account") val fromAccount: String = "",
    val account: String = "",
    val handoff: String = "",
    @SerialName("thread_id") val threadId: String = "",
    val message: String = ""
)

@Serializable
data class SwapRetryConfirmPayload(
    val reason: String = "",
    @SerialName("from_account") val fromAccount: String = "",
    @SerialName("to_account") val toAccount: String = "",
    val message: String = ""
)

@Serializable
data class TurnDonePayload(
    @SerialName("stop_reason") val stopReason: String = "",
    val reason: String = ""
)

@Serializable
data class TurnErrorPayload(
    val message: String = "",
    val error: String = "",
    val code: String = ""
)

@Serializable
data class TitleUpdatedPayload(
    val title: String = ""
)

// -----------------------------------------------------------------------------
// agy-swap Quota & Account Rotation Models
// -----------------------------------------------------------------------------

@Serializable
data class QuotaBucket(
    val id: String = "",
    val name: String = "",
    @SerialName("remaining_fraction") val remainingFraction: Double = 0.0,
    @SerialName("reset_at") val resetAt: String = "",
    val window: String = ""
)

@Serializable
data class QuotaGroup(
    val id: String = "",
    val name: String = "",
    val buckets: List<QuotaBucket> = emptyList()
)

@Serializable
data class AccountQuota(
    val email: String = "",
    @SerialName("masked_email") val maskedEmail: String = "",
    val name: String = "",
    @SerialName("tier_id") val tierId: String = "",
    @SerialName("tier_name") val tierName: String = "",
    @SerialName("is_pro") val isPro: Boolean = false,
    val active: Boolean = false,
    val protected: Boolean = false,
    @SerialName("has_token") val hasToken: Boolean = false,
    @SerialName("observed_at") val observedAt: String = "",
    val groups: List<QuotaGroup> = emptyList()
)

@Serializable
data class AutoSwapStatus(
    val enabled: Boolean = false,
    val mode: String = "",
    @SerialName("handoff_mode") val handoffMode: String = "",
    @SerialName("tier_policy") val tierPolicy: String = "",
    @SerialName("exclude_free_tier") val excludeFreeTier: Boolean = false,
    @SerialName("circuit_open") val circuitOpen: Boolean = false,
    @SerialName("circuit_reason") val circuitReason: String = "",
    @SerialName("dwell_remaining_seconds") val dwellRemainingSeconds: Int = 0,
    @SerialName("min_dwell_seconds") val minDwellSeconds: Int = 0,
    @SerialName("swaps_1h") val swaps1h: Int = 0,
    @SerialName("max_swaps_per_hour") val maxSwapsPerHour: Int = 0,
    @SerialName("swaps_24h") val swaps24h: Int = 0,
    @SerialName("max_swaps_per_day") val maxSwapsPerDay: Int = 0,
    @SerialName("last_swap_email") val lastSwapEmail: String = ""
)

@Serializable
data class SwapSnapshot(
    @SerialName("active_email") val activeEmail: String = "",
    @SerialName("pro_accounts") val proAccounts: List<AccountQuota> = emptyList(),
    @SerialName("free_accounts") val freeAccounts: List<AccountQuota> = emptyList(),
    @SerialName("auto_swap") val autoSwap: AutoSwapStatus = AutoSwapStatus(),
    @SerialName("recommended_email") val recommendedEmail: String = "",
    @SerialName("fetched_at") val fetchedAt: String = ""
)

@Serializable
data class SwapSnapshotResult(
    val snapshot: SwapSnapshot
)

@Serializable
data class SwapSwitchParams(
    val account: String
)

// -----------------------------------------------------------------------------
// Workspace & Git Diff Models
// -----------------------------------------------------------------------------

@Serializable
data class ProjectInfo(
    val name: String,
    val path: String,
    @SerialName("git_branch") val gitBranch: String = "",
    @SerialName("is_git_repo") val isGitRepo: Boolean = false,
    @SerialName("dirty_files") val dirtyFiles: Int = 0,
    @SerialName("added_lines") val addedLines: Int = 0,
    @SerialName("removed_lines") val removedLines: Int = 0
)

@Serializable
data class WorkspaceProjectsResult(
    val projects: List<ProjectInfo> = emptyList()
)

@Serializable
data class WorkspaceFilesSearchParams(
    @SerialName("project_path") val projectPath: String,
    val query: String = "",
    val limit: Int = 50
)

@Serializable
data class WorkspaceFilesSearchResult(
    val files: List<String> = emptyList()
)

@Serializable
data class GitStatusParams(
    @SerialName("project_path") val projectPath: String
)

@Serializable
data class ChangedFile(
    val path: String,
    val status: String = "",
    val untracked: Boolean = false,
    val binary: Boolean = false,
    val added: Int = 0,
    val removed: Int = 0
)

@Serializable
data class GitStatusResult(
    val files: List<ChangedFile> = emptyList()
)

@Serializable
data class GitDiffParams(
    @SerialName("project_path") val projectPath: String,
    @SerialName("rel_file") val relFile: String
)

@Serializable
data class FileDiff(
    val path: String,
    val binary: Boolean = false,
    val truncated: Boolean = false,
    @SerialName("unified_diff") val unifiedDiff: String = ""
)

@Serializable
data class GitDiffResult(
    val diff: FileDiff
)

// -----------------------------------------------------------------------------
// Desktop Transcript Monitor Models (Read-Only)
// -----------------------------------------------------------------------------

@Serializable
data class DesktopListParams(
    val limit: Int = 50
)

@Serializable
data class DesktopConversation(
    val id: String,
    val title: String = "",
    @SerialName("updated_at") val updatedAt: String = "",
    val active: Boolean = false,
    @SerialName("step_count") val stepCount: Int = 0
)

@Serializable
data class DesktopListResult(
    val conversations: List<DesktopConversation> = emptyList()
)

@Serializable
data class DesktopTranscriptParams(
    @SerialName("conv_id") val convId: String,
    @SerialName("after_step") val afterStep: Int = -1
)

@Serializable
data class TranscriptEntry(
    @SerialName("step_index") val stepIndex: Int,
    val source: String = "",
    val type: String = "",
    val status: String = "",
    @SerialName("created_at") val createdAt: String = "",
    val content: String = "",
    val thinking: String = "",
    val model: String = "",
    @SerialName("tool_calls") val toolCalls: List<JsonElement> = emptyList(),
    @SerialName("truncated_fields") val truncatedFields: List<String> = emptyList()
)

@Serializable
data class DesktopTranscriptResult(
    @SerialName("conv_id") val convId: String,
    val entries: List<TranscriptEntry> = emptyList()
)

@Serializable
data class DesktopUpdateEvent(
    @SerialName("conv_id") val convId: String,
    val entry: TranscriptEntry,
    @SerialName("turn_finished") val turnFinished: Boolean = false
)
