package app.agyremote.android.ui.quota

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import app.agyremote.android.net.AccountQuota
import app.agyremote.android.net.AutoSwapStatus
import app.agyremote.android.net.QuotaGroup
import app.agyremote.android.net.RpcEvent
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.SwapSnapshot
import app.agyremote.android.net.SwapSnapshotResult
import app.agyremote.android.net.SwapSwitchParams
import app.agyremote.android.ui.chat.ChatRpcTransport
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.encodeToJsonElement
import java.time.Duration
import java.time.Instant

data class AccountDisplayItem(
    val email: String,
    val displayEmail: String,
    val name: String,
    val tierName: String,
    val isPro: Boolean,
    val active: Boolean,
    val isRecommended: Boolean,
    val protected: Boolean,
    val hasToken: Boolean,
    val minRemainingFraction: Float,
    val groups: List<QuotaGroup>,
    val earliestResetAt: String,
)

data class QuotaUiState(
    val proAccounts: List<AccountDisplayItem> = emptyList(),
    val freeAccounts: List<AccountDisplayItem> = emptyList(),
    val freeSectionExpanded: Boolean = false,
    val maskEmails: Boolean = true,
    val activeEmail: String = "",
    val recommendedEmail: String = "",
    val autoSwap: AutoSwapStatus = AutoSwapStatus(),
    val fetchedAt: String = "",
    val isLoading: Boolean = false,
    val isMutating: Boolean = false,
    val errorMessage: String? = null,
)

object QuotaUiMapper {
    fun fromSnapshot(
        snapshot: SwapSnapshot?,
        maskEmails: Boolean,
        freeSectionExpanded: Boolean,
        isLoading: Boolean = false,
        isMutating: Boolean = false,
        errorMessage: String? = null,
    ): QuotaUiState {
        if (snapshot == null) {
            return QuotaUiState(
                freeSectionExpanded = freeSectionExpanded,
                maskEmails = maskEmails,
                isLoading = isLoading,
                isMutating = isMutating,
                errorMessage = errorMessage,
            )
        }

        val proItems = snapshot.proAccounts.map { acc ->
            mapAccount(acc, snapshot, maskEmails)
        }
        val freeItems = snapshot.freeAccounts.map { acc ->
            mapAccount(acc, snapshot, maskEmails)
        }

        return QuotaUiState(
            proAccounts = proItems,
            freeAccounts = freeItems,
            freeSectionExpanded = freeSectionExpanded,
            maskEmails = maskEmails,
            activeEmail = snapshot.activeEmail,
            recommendedEmail = snapshot.recommendedEmail,
            autoSwap = snapshot.autoSwap,
            fetchedAt = snapshot.fetchedAt,
            isLoading = isLoading,
            isMutating = isMutating,
            errorMessage = errorMessage,
        )
    }

    private fun mapAccount(
        acc: AccountQuota,
        snapshot: SwapSnapshot,
        maskEmails: Boolean,
    ): AccountDisplayItem {
        val buckets = acc.groups.flatMap { it.buckets }
        val minFraction = buckets.minOfOrNull { it.remainingFraction.toFloat() }
            ?.coerceIn(0f, 1f)
            ?: if (acc.hasToken) 1f else 0f
        val resetAt = buckets.mapNotNull { it.resetAt.trim().takeIf { s -> s.isNotEmpty() } }
            .minOrNull()
            .orEmpty()
        val displayEmail = if (maskEmails) {
            acc.maskedEmail.ifBlank { maskEmail(acc.email) }
        } else {
            acc.email.ifBlank { acc.maskedEmail }
        }
        val isActive = acc.active || (snapshot.activeEmail.isNotBlank() && acc.email == snapshot.activeEmail)
        val isRec = snapshot.recommendedEmail.isNotBlank() && acc.email == snapshot.recommendedEmail

        return AccountDisplayItem(
            email = acc.email,
            displayEmail = displayEmail,
            name = acc.name,
            tierName = acc.tierName.ifBlank { if (acc.isPro) "Pro" else "Free" },
            isPro = acc.isPro,
            active = isActive,
            isRecommended = isRec,
            protected = acc.protected,
            hasToken = acc.hasToken,
            minRemainingFraction = minFraction,
            groups = acc.groups,
            earliestResetAt = resetAt,
        )
    }

    fun maskEmail(email: String): String {
        val trimmed = email.trim()
        val atIdx = trimmed.indexOf('@')
        if (atIdx <= 1) return trimmed
        val local = trimmed.substring(0, atIdx)
        val domain = trimmed.substring(atIdx)
        return "${local.first()}***${local.last()}$domain"
    }

    fun formatResetCountdown(resetAtIso: String, nowMs: Long = System.currentTimeMillis()): String {
        val raw = resetAtIso.trim()
        if (raw.isEmpty()) return ""
        val target = runCatching { Instant.parse(raw) }.getOrNull() ?: return raw
        val remaining = Duration.between(Instant.ofEpochMilli(nowMs), target)
        if (remaining.isNegative || remaining.isZero) return "Sıfırlandı"
        val totalMinutes = remaining.toMinutes()
        val hours = totalMinutes / 60
        val mins = totalMinutes % 60
        return when {
            hours >= 24 -> "${hours / 24}g ${hours % 24}sa"
            hours > 0 -> "${hours}sa ${mins}dk"
            else -> "${mins}dk"
        }
    }
}

/**
 * Manages agy-swap quota state, Pro/Free partitioning, email masking, and account switches.
 */
class QuotaViewModel(
    private val transport: ChatRpcTransport,
    initialMaskEmails: Boolean = true,
    private val onMaskEmailsChanged: (Boolean) -> Unit = {},
) : ViewModel() {

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private var latestSnapshot: SwapSnapshot? = null

    private val _uiState = MutableStateFlow(QuotaUiState(maskEmails = initialMaskEmails))
    val uiState: StateFlow<QuotaUiState> = _uiState.asStateFlow()

    init {
        viewModelScope.launch {
            transport.events.collect { event ->
                if (event is RpcEvent.SwapUpdated) {
                    applySnapshot(event.snapshot)
                }
            }
        }
    }

    fun applySnapshot(snapshot: SwapSnapshot) {
        latestSnapshot = snapshot
        _uiState.update { cur ->
            QuotaUiMapper.fromSnapshot(
                snapshot = snapshot,
                maskEmails = cur.maskEmails,
                freeSectionExpanded = cur.freeSectionExpanded,
                isLoading = false,
                isMutating = false,
                errorMessage = null,
            )
        }
    }

    fun setMaskEmails(masked: Boolean) {
        onMaskEmailsChanged(masked)
        _uiState.update { cur ->
            QuotaUiMapper.fromSnapshot(
                snapshot = latestSnapshot,
                maskEmails = masked,
                freeSectionExpanded = cur.freeSectionExpanded,
                isLoading = cur.isLoading,
                isMutating = cur.isMutating,
                errorMessage = cur.errorMessage,
            )
        }
    }

    fun toggleMaskEmails() {
        setMaskEmails(!_uiState.value.maskEmails)
    }

    fun toggleFreeSectionExpanded() {
        _uiState.update { cur ->
            cur.copy(freeSectionExpanded = !cur.freeSectionExpanded)
        }
    }

    fun loadSnapshot() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, errorMessage = null) }
            transport.rpc(RpcMethod.SWAP_SNAPSHOT)
                .onSuccess { elem -> handleSnapshotResult(elem) }
                .onFailure { err ->
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            errorMessage = err.message ?: "Kota bilgisi alınamadı",
                        )
                    }
                }
        }
    }

    fun refresh() {
        viewModelScope.launch {
            _uiState.update { it.copy(isLoading = true, errorMessage = null) }
            transport.rpc(RpcMethod.SWAP_REFRESH)
                .onSuccess { elem -> handleSnapshotResult(elem) }
                .onFailure { err ->
                    _uiState.update {
                        it.copy(
                            isLoading = false,
                            errorMessage = err.message ?: "Kota yenilenemedi",
                        )
                    }
                }
        }
    }

    fun switchToAccount(email: String) {
        val target = email.trim()
        if (target.isEmpty()) return
        viewModelScope.launch {
            _uiState.update { it.copy(isMutating = true, errorMessage = null) }
            val params = json.encodeToJsonElement(SwapSwitchParams(account = target))
            transport.rpc(RpcMethod.SWAP_SWITCH, params)
                .onSuccess { elem -> handleSnapshotResult(elem) }
                .onFailure { err ->
                    _uiState.update {
                        it.copy(
                            isMutating = false,
                            errorMessage = err.message ?: "Hesap değiştirilemedi",
                        )
                    }
                }
        }
    }

    fun nextAccount() {
        viewModelScope.launch {
            _uiState.update { it.copy(isMutating = true, errorMessage = null) }
            transport.rpc(RpcMethod.SWAP_NEXT)
                .onSuccess { elem -> handleSnapshotResult(elem) }
                .onFailure { err ->
                    _uiState.update {
                        it.copy(
                            isMutating = false,
                            errorMessage = err.message ?: "Sonraki hesaba geçilemedi",
                        )
                    }
                }
        }
    }

    fun dismissError() {
        _uiState.update { it.copy(errorMessage = null) }
    }

    private fun handleSnapshotResult(elem: JsonElement) {
        val snap = runCatching {
            json.decodeFromJsonElement(SwapSnapshotResult.serializer(), elem).snapshot
        }.getOrElse {
            runCatching { json.decodeFromJsonElement(SwapSnapshot.serializer(), elem) }.getOrNull()
        }
        if (snap != null) {
            applySnapshot(snap)
        } else {
            _uiState.update { it.copy(isLoading = false, isMutating = false) }
        }
    }
}
