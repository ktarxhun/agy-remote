package app.agyremote.android.ui.drawer

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Computer
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Security
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalDrawerSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.agyremote.android.net.ConnectionState
import app.agyremote.android.net.DesktopConversation
import app.agyremote.android.net.ProjectInfo
import app.agyremote.android.net.SessionStatus
import app.agyremote.android.net.SessionSummary
import app.agyremote.android.ui.chat.ChatUiState
import app.agyremote.android.ui.skia.QuotaCanvasGauge
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlin.math.roundToInt

/**
 * Left slide-out drawer displaying grouped Antigravity sessions, read-only desktop monitor
 * transcripts, E2EE/Cloudflare status, and active agy-swap summary.
 */
@Composable
fun SessionsDrawer(
    uiState: ChatUiState,
    onCreateSession: (projectPath: String) -> Unit,
    onOpenNewSessionSheet: (() -> Unit)? = null,
    onSelectSession: (threadId: String) -> Unit,
    onRenameSession: (threadId: String, newTitle: String) -> Unit,
    onDeleteSession: (threadId: String) -> Unit,
    onSelectDesktopConversation: (DesktopConversation) -> Unit,
    onOpenQuotaSheet: () -> Unit,
    onOpenSettings: () -> Unit,
) {
    val colors = AgyTheme.colors
    var searchQuery by remember { mutableStateOf("") }
    var desktopExpanded by remember { mutableStateOf(true) }
    var showProjectPicker by remember { mutableStateOf(false) }
    var renameTarget by remember { mutableStateOf<SessionSummary?>(null) }
    var renameDraft by remember { mutableStateOf("") }
    var deleteTarget by remember { mutableStateOf<SessionSummary?>(null) }

    val query = searchQuery.trim().lowercase()
    val filteredSessions = remember(uiState.sessions, query) {
        if (query.isEmpty()) {
            uiState.sessions
        } else {
            uiState.sessions.filter { s ->
                s.title.lowercase().contains(query) ||
                    s.projectPath.lowercase().contains(query) ||
                    s.threadId.lowercase().contains(query)
            }
        }
    }
    val groupedSessions = remember(filteredSessions) {
        groupSessionsByRecency(filteredSessions)
    }

    val filteredDesktop = remember(uiState.desktopConversations, query) {
        if (query.isEmpty()) {
            uiState.desktopConversations
        } else {
            uiState.desktopConversations.filter { c ->
                c.title.lowercase().contains(query) || c.id.lowercase().contains(query)
            }
        }
    }

    ModalDrawerSheet(
        drawerContainerColor = colors.surface,
        drawerContentColor = colors.textPrimary,
        modifier = Modifier.width(316.dp),
    ) {
        Column(
            modifier = Modifier
                .fillMaxHeight()
                .statusBarsPadding()
                .navigationBarsPadding(),
        ) {
            // Top bar + Search + New Session CTA
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 14.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = "Oturumlar",
                        style = AgyTypography.title,
                        color = colors.textPrimary,
                    )
                    if (uiState.backgroundApprovalCount > 0) {
                        Surface(
                            shape = RoundedCornerShape(999.dp),
                            color = colors.approvalAmber.copy(alpha = 0.18f),
                            border = BorderStroke(1.dp, colors.approvalAmber.copy(alpha = 0.5f)),
                        ) {
                            Text(
                                text = "${uiState.backgroundApprovalCount} onay",
                                style = AgyTypography.caption,
                                color = colors.approvalAmber,
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 3.dp),
                            )
                        }
                    }
                }

                Button(
                    onClick = {
                        if (onOpenNewSessionSheet != null) {
                            onOpenNewSessionSheet()
                        } else {
                            when {
                                uiState.projects.size == 1 -> onCreateSession(uiState.projects.first().path)
                                uiState.projects.isNotEmpty() -> showProjectPicker = true
                                else -> onCreateSession(uiState.activeThread?.projectPath.orEmpty())
                            }
                        }
                    },
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(44.dp),
                    shape = RoundedCornerShape(12.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    ),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Add,
                        contentDescription = null,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(modifier = Modifier.width(6.dp))
                    Text("Yeni Oturum", style = AgyTypography.label)
                }

                OutlinedTextField(
                    value = searchQuery,
                    onValueChange = { searchQuery = it },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                    placeholder = {
                        Text(
                            text = "Oturum ara...",
                            style = AgyTypography.bodyMedium,
                            color = colors.textMuted,
                        )
                    },
                    leadingIcon = {
                        Icon(
                            imageVector = Icons.Rounded.Search,
                            contentDescription = null,
                            tint = colors.textMuted,
                            modifier = Modifier.size(18.dp),
                        )
                    },
                    textStyle = AgyTypography.bodyMedium,
                    shape = RoundedCornerShape(12.dp),
                    colors = OutlinedTextFieldDefaults.colors(
                        focusedBorderColor = colors.accent,
                        unfocusedBorderColor = colors.border,
                        focusedContainerColor = colors.background,
                        unfocusedContainerColor = colors.background,
                        focusedTextColor = colors.textPrimary,
                        unfocusedTextColor = colors.textPrimary,
                        cursorColor = colors.accent,
                    ),
                )
            }

            HorizontalDivider(color = colors.border, thickness = 1.dp)

            LazyColumn(
                modifier = Modifier.weight(1f),
                contentPadding = PaddingValues(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                if (groupedSessions.isEmpty()) {
                    item(key = "empty_sessions") {
                        Text(
                            text = if (query.isEmpty()) {
                                "Henüz aktif veya kayıtlı agy oturumu yok."
                            } else {
                                "Arama ile eşleşen oturum bulunamadı."
                            },
                            style = AgyTypography.bodyMedium,
                            color = colors.textMuted,
                            modifier = Modifier.padding(horizontal = 8.dp, vertical = 12.dp),
                        )
                    }
                } else {
                    groupedSessions.forEach { (bucketLabel, list) ->
                        item(key = "header_$bucketLabel") {
                            Text(
                                text = bucketLabel,
                                style = AgyTypography.caption,
                                fontWeight = FontWeight.SemiBold,
                                color = colors.textMuted,
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 6.dp),
                            )
                        }
                        items(list, key = { it.threadId }) { session ->
                            SessionDrawerRow(
                                session = session,
                                isActive = session.threadId == uiState.activeThread?.threadId,
                                hasBackgroundApproval = session.threadId in uiState.backgroundApprovalThreadIds,
                                onSelect = { onSelectSession(session.threadId) },
                                onRename = {
                                    renameTarget = session
                                    renameDraft = session.title
                                },
                                onDelete = {
                                    deleteTarget = session
                                },
                            )
                        }
                    }
                }

                // Collapsible Desktop Read-Only Monitor section
                item(key = "desktop_header") {
                    Spacer(modifier = Modifier.height(10.dp))
                    HorizontalDivider(color = colors.border, thickness = 1.dp)
                    Spacer(modifier = Modifier.height(8.dp))
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(10.dp))
                            .clickable { desktopExpanded = !desktopExpanded }
                            .padding(horizontal = 8.dp, vertical = 8.dp),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                            modifier = Modifier.weight(1f),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Computer,
                                contentDescription = null,
                                tint = colors.textSecondary,
                                modifier = Modifier.size(16.dp),
                            )
                            Text(
                                text = "Masaüstü İzleme (Salt Okunur)",
                                style = AgyTypography.label,
                                color = colors.textSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        Icon(
                            imageVector = if (desktopExpanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                            contentDescription = null,
                            tint = colors.textMuted,
                            modifier = Modifier.size(18.dp),
                        )
                    }
                }

                if (desktopExpanded) {
                    if (filteredDesktop.isEmpty()) {
                        item(key = "desktop_empty") {
                            Text(
                                text = "Masaüstü etkinliği bulunamadı.",
                                style = AgyTypography.caption,
                                color = colors.textMuted,
                                modifier = Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                            )
                        }
                    } else {
                        items(filteredDesktop, key = { "desk_${it.id}" }) { conv ->
                            DesktopConversationRow(
                                conversation = conv,
                                onClick = { onSelectDesktopConversation(conv) },
                            )
                        }
                    }
                }
            }

            HorizontalDivider(color = colors.border, thickness = 1.dp)

            // Footer: E2EE + Cloudflare status, active agy-swap summary, Settings button
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.background.copy(alpha = 0.55f))
                    .padding(horizontal = 14.dp, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Security,
                            contentDescription = null,
                            tint = colors.success,
                            modifier = Modifier.size(15.dp),
                        )
                        Text(
                            text = "E2EE · Cloudflare",
                            style = AgyTypography.caption,
                            color = colors.textSecondary,
                        )
                    }
                    ConnectionStatusBadge(connectionState = uiState.connectionState)
                }

                Surface(
                    onClick = onOpenQuotaSheet,
                    shape = RoundedCornerShape(10.dp),
                    color = colors.surfaceSecondary,
                    border = BorderStroke(1.dp, colors.border),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.padding(horizontal = 10.dp, vertical = 8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = uiState.activeAccountEmail.ifBlank { "agy-swap hesabı" },
                                style = AgyTypography.caption,
                                color = colors.textPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            Text(
                                text = "%${(uiState.activeAccountQuotaFraction * 100f).roundToInt()}",
                                style = AgyTypography.codeSmall,
                                color = colors.textSecondary,
                            )
                        }
                        QuotaCanvasGauge(
                            fraction = uiState.activeAccountQuotaFraction,
                            isPro = uiState.activeAccountIsPro,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(6.dp),
                        )
                    }
                }

                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(10.dp))
                        .clickable(onClick = onOpenSettings)
                        .padding(horizontal = 6.dp, vertical = 6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Settings,
                        contentDescription = null,
                        tint = colors.textSecondary,
                        modifier = Modifier.size(18.dp),
                    )
                    Text(
                        text = "Ayarlar",
                        style = AgyTypography.bodyMedium,
                        color = colors.textPrimary,
                    )
                }
            }
        }
    }

    if (showProjectPicker) {
        ProjectPickerDialog(
            projects = uiState.projects,
            onSelect = { proj ->
                showProjectPicker = false
                onCreateSession(proj.path)
            },
            onDismiss = { showProjectPicker = false },
        )
    }

    renameTarget?.let { target ->
        AlertDialog(
            onDismissRequest = { renameTarget = null },
            containerColor = colors.surface,
            titleContentColor = colors.textPrimary,
            title = { Text("Oturumu Yeniden Adlandır") },
            text = {
                OutlinedTextField(
                    value = renameDraft,
                    onValueChange = { renameDraft = it },
                    singleLine = true,
                    placeholder = { Text("Oturum başlığı") },
                    colors = OutlinedTextFieldDefaults.colors(
                        focusedBorderColor = colors.accent,
                        unfocusedBorderColor = colors.border,
                        focusedTextColor = colors.textPrimary,
                        unfocusedTextColor = colors.textPrimary,
                    ),
                )
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        onRenameSession(target.threadId, renameDraft)
                        renameTarget = null
                    },
                ) {
                    Text("Kaydet", color = colors.accent)
                }
            },
            dismissButton = {
                TextButton(onClick = { renameTarget = null }) {
                    Text("İptal", color = colors.textSecondary)
                }
            },
        )
    }

    deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = { deleteTarget = null },
            containerColor = colors.surface,
            titleContentColor = colors.textPrimary,
            textContentColor = colors.textSecondary,
            title = { Text("Oturum Silinsin mi?") },
            text = {
                Text("\"${target.title.ifBlank { "Yeni Oturum" }}\" oturumu kapatılıp listeden kaldırılacak.")
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        onDeleteSession(target.threadId)
                        deleteTarget = null
                    },
                ) {
                    Text("Sil", color = colors.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { deleteTarget = null }) {
                    Text("İptal", color = colors.textSecondary)
                }
            },
        )
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun SessionDrawerRow(
    session: SessionSummary,
    isActive: Boolean,
    hasBackgroundApproval: Boolean,
    onSelect: () -> Unit,
    onRename: () -> Unit,
    onDelete: () -> Unit,
) {
    val colors = AgyTheme.colors
    var menuExpanded by remember { mutableStateOf(false) }

    val projectName = session.projectPath.substringAfterLast('/').ifBlank { "Proje" }
    val bgColor = if (isActive) colors.surfaceSecondary else Color.Transparent
    val border = if (isActive) BorderStroke(1.dp, colors.border) else null

    Surface(
        shape = RoundedCornerShape(10.dp),
        color = bgColor,
        border = border,
        modifier = Modifier
            .fillMaxWidth()
            .combinedClickable(
                onClick = onSelect,
                onLongClick = { menuExpanded = true },
            ),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(start = 10.dp, end = 2.dp, top = 8.dp, bottom = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            SessionStatusDot(
                status = session.status,
                forceApprovalAmber = hasBackgroundApproval,
                hasContent = session.title.isNotBlank() || session.conversationId.isNotBlank(),
            )
            Spacer(modifier = Modifier.width(10.dp))
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = session.title.ifBlank { "Yeni Oturum" },
                    style = AgyTypography.bodyMedium,
                    fontWeight = if (isActive) FontWeight.SemiBold else FontWeight.Normal,
                    color = colors.textPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = projectName,
                    style = AgyTypography.caption,
                    color = colors.textMuted,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Box {
                IconButton(
                    onClick = { menuExpanded = true },
                    modifier = Modifier.size(32.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.MoreVert,
                        contentDescription = "Oturum İşlemleri",
                        tint = colors.textMuted,
                        modifier = Modifier.size(16.dp),
                    )
                }
                DropdownMenu(
                    expanded = menuExpanded,
                    onDismissRequest = { menuExpanded = false },
                    containerColor = colors.surfaceSecondary,
                ) {
                    DropdownMenuItem(
                        text = { Text("Yeniden Adlandır", color = colors.textPrimary) },
                        leadingIcon = {
                            Icon(Icons.Rounded.Edit, contentDescription = null, tint = colors.textSecondary)
                        },
                        onClick = {
                            menuExpanded = false
                            onRename()
                        },
                    )
                    DropdownMenuItem(
                        text = { Text("Sil", color = colors.error) },
                        leadingIcon = {
                            Icon(Icons.Rounded.Delete, contentDescription = null, tint = colors.error)
                        },
                        onClick = {
                            menuExpanded = false
                            onDelete()
                        },
                    )
                }
            }
        }
    }
}

@Composable
private fun SessionStatusDot(
    status: String,
    forceApprovalAmber: Boolean,
    hasContent: Boolean,
) {
    val colors = AgyTheme.colors
    val isWaiting = forceApprovalAmber ||
        status == SessionStatus.WAITING_PERMISSION ||
        status == SessionStatus.WAITING_QUESTION ||
        status == SessionStatus.WAITING_SWAP_CONFIRM
    val isRunning = status == SessionStatus.RUNNING

    val pulseAlpha = if (isRunning) {
        val transition = rememberInfiniteTransition(label = "sessionPulse")
        val alpha by transition.animateFloat(
            initialValue = 0.4f,
            targetValue = 1f,
            animationSpec = infiniteRepeatable(
                animation = tween(durationMillis = 700),
                repeatMode = RepeatMode.Reverse,
            ),
            label = "sessionPulseAlpha",
        )
        alpha
    } else {
        1f
    }

    val dotColor = when {
        isWaiting -> colors.approvalAmber
        isRunning -> colors.running
        status == SessionStatus.IDLE && hasContent -> colors.success
        else -> colors.textMuted
    }

    Box(
        modifier = Modifier
            .size(9.dp)
            .alpha(pulseAlpha)
            .clip(CircleShape)
            .background(dotColor),
    )
}

@Composable
private fun DesktopConversationRow(
    conversation: DesktopConversation,
    onClick: () -> Unit,
) {
    val colors = AgyTheme.colors
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(10.dp))
            .clickable(onClick = onClick)
            .padding(horizontal = 10.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Box(
            modifier = Modifier
                .size(8.dp)
                .clip(CircleShape)
                .background(if (conversation.active) colors.running else colors.textMuted),
        )
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = conversation.title.ifBlank { "Masaüstü Oturumu" },
                style = AgyTypography.bodyMedium,
                color = colors.textPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = "${conversation.stepCount} adım · Salt okunur",
                style = AgyTypography.caption,
                color = colors.textMuted,
            )
        }
    }
}

@Composable
private fun ConnectionStatusBadge(connectionState: ConnectionState) {
    val colors = AgyTheme.colors
    val (dotColor, label) = when (connectionState) {
        ConnectionState.CONNECTED -> colors.success to "Bağlı"
        ConnectionState.CONNECTING -> colors.approvalAmber to "Bağlanıyor"
        ConnectionState.RECONNECTING -> colors.approvalAmber to "Yeniden bağlanıyor"
        ConnectionState.DISCONNECTED -> colors.error to "Bağlı değil"
    }
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        Box(
            modifier = Modifier
                .size(7.dp)
                .clip(CircleShape)
                .background(dotColor),
        )
        Text(
            text = label,
            style = AgyTypography.caption,
            color = colors.textSecondary,
        )
    }
}

@Composable
private fun ProjectPickerDialog(
    projects: List<ProjectInfo>,
    onSelect: (ProjectInfo) -> Unit,
    onDismiss: () -> Unit,
) {
    val colors = AgyTheme.colors
    AlertDialog(
        onDismissRequest = onDismiss,
        containerColor = colors.surface,
        titleContentColor = colors.textPrimary,
        title = { Text("Proje Seçin") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                projects.forEach { proj ->
                    Surface(
                        onClick = { onSelect(proj) },
                        shape = RoundedCornerShape(10.dp),
                        color = colors.surfaceSecondary,
                        border = BorderStroke(1.dp, colors.border),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(modifier = Modifier.padding(12.dp)) {
                            Text(
                                text = proj.name,
                                style = AgyTypography.bodyMedium,
                                fontWeight = FontWeight.SemiBold,
                                color = colors.textPrimary,
                            )
                            Text(
                                text = if (proj.gitBranch.isNotBlank()) {
                                    "${proj.gitBranch} · ${proj.path}"
                                } else {
                                    proj.path
                                },
                                style = AgyTypography.caption,
                                color = colors.textMuted,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        },
        confirmButton = {},
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text("İptal", color = colors.textSecondary)
            }
        },
    )
}

internal fun groupSessionsByRecency(sessions: List<SessionSummary>): List<Pair<String, List<SessionSummary>>> {
    val zone = ZoneId.systemDefault()
    val today = LocalDate.now(zone)
    val yesterday = today.minusDays(1)

    val todayList = mutableListOf<SessionSummary>()
    val yesterdayList = mutableListOf<SessionSummary>()
    val olderList = mutableListOf<SessionSummary>()

    sessions.forEach { session ->
        val date = runCatching {
            Instant.parse(session.updatedAt).atZone(zone).toLocalDate()
        }.getOrNull()
        when (date) {
            today -> todayList += session
            yesterday -> yesterdayList += session
            null -> todayList += session
            else -> olderList += session
        }
    }

    return buildList {
        if (todayList.isNotEmpty()) add("Bugün" to todayList)
        if (yesterdayList.isNotEmpty()) add("Dün" to yesterdayList)
        if (olderList.isNotEmpty()) add("Önceki" to olderList)
    }
}
