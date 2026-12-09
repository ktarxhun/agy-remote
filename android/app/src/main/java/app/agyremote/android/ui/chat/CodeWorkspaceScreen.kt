package app.agyremote.android.ui.chat

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.ArrowDownward
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.Menu
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DrawerValue
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalNavigationDrawer
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.material3.rememberDrawerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import app.agyremote.android.net.DesktopConversation
import app.agyremote.android.ui.drawer.SessionsDrawer
import app.agyremote.android.ui.skia.QuotaRingGauge
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlinx.coroutines.launch
import kotlin.math.roundToInt

/**
 * Primary Claude Code mobile workspace screen wired to [ChatViewModel].
 */
@Composable
fun CodeWorkspaceScreen(
    viewModel: ChatViewModel,
    onOpenNewSessionSheet: (() -> Unit)? = null,
    onOpenQuotaSheet: () -> Unit,
    onOpenDiffScreen: () -> Unit,
    onViewFullDiff: (InlineDiffData) -> Unit,
    onSelectDesktopConversation: (DesktopConversation) -> Unit,
    onOpenSettings: () -> Unit,
    onLock: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val uiState by viewModel.uiState.collectAsStateWithLifecycle()

    CodeWorkspaceContent(
        uiState = uiState,
        onCreateSession = viewModel::createSession,
        onOpenNewSessionSheet = onOpenNewSessionSheet,
        onSelectSession = viewModel::selectSession,
        onRenameSession = viewModel::renameSession,
        onDeleteSession = viewModel::deleteSession,
        onSelectDesktopConversation = onSelectDesktopConversation,
        onOpenQuotaSheet = onOpenQuotaSheet,
        onOpenDiffScreen = onOpenDiffScreen,
        onViewFullDiff = onViewFullDiff,
        onOpenSettings = onOpenSettings,
        onLock = onLock,
        onComposerTextChange = viewModel::updateComposerText,
        onSendOrSteer = { viewModel.sendPrompt() },
        onCancelTurn = viewModel::cancelTurn,
        onAttachImage = viewModel::attachImage,
        onAttachFileRef = viewModel::attachFileRef,
        onRemoveAttachment = viewModel::removeAttachment,
        onSearchWorkspaceFiles = viewModel::searchWorkspaceFiles,
        onSelectModel = viewModel::setModel,
        onSelectEffort = viewModel::setEffort,
        onSelectMode = viewModel::setMode,
        onRespondPermission = viewModel::respondPermission,
        onConfirmSwapRetry = viewModel::confirmSwapRetry,
        onRespondQuestion = viewModel::respondQuestion,
        onDismissError = viewModel::dismissError,
        onError = viewModel::reportError,
        modifier = modifier,
    )
}

/**
 * Stateless workspace UI combining [ModalNavigationDrawer] ([SessionsDrawer]),
 * Claude Code mobile Top App Bar, smart-scrolling [TimelineItem] stream,
 * pinned [ApprovalAndQuestionHost], and [FloatingComposer].
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun CodeWorkspaceContent(
    uiState: ChatUiState,
    onCreateSession: (projectPath: String) -> Unit,
    onOpenNewSessionSheet: (() -> Unit)? = null,
    onSelectSession: (threadId: String) -> Unit,
    onRenameSession: (threadId: String, newTitle: String) -> Unit,
    onDeleteSession: (threadId: String) -> Unit,
    onSelectDesktopConversation: (DesktopConversation) -> Unit,
    onOpenQuotaSheet: () -> Unit,
    onOpenDiffScreen: () -> Unit,
    onViewFullDiff: (InlineDiffData) -> Unit,
    onOpenSettings: () -> Unit,
    onLock: () -> Unit,
    onComposerTextChange: (String) -> Unit,
    onSendOrSteer: () -> Unit,
    onCancelTurn: () -> Unit,
    onAttachImage: (name: String, mimeType: String, dataBase64: String, previewUri: String?) -> Unit,
    onAttachFileRef: (path: String) -> Unit,
    onRemoveAttachment: (index: Int) -> Unit,
    onSearchWorkspaceFiles: (query: String) -> Unit,
    onSelectModel: (String) -> Unit,
    onSelectEffort: (String) -> Unit,
    onSelectMode: (String) -> Unit,
    onRespondPermission: (String) -> Unit,
    onConfirmSwapRetry: (Boolean) -> Unit,
    onRespondQuestion: (String, String?) -> Unit,
    onDismissError: () -> Unit,
    onError: (String) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val colors = AgyTheme.colors
    val scope = rememberCoroutineScope()
    val drawerState = rememberDrawerState(initialValue = DrawerValue.Closed)
    val listState = rememberLazyListState()

    val isAtBottom by remember {
        derivedStateOf {
            val info = listState.layoutInfo
            val total = info.totalItemsCount
            if (total == 0) {
                true
            } else {
                val lastVisible = info.visibleItemsInfo.lastOrNull()?.index ?: 0
                lastVisible >= total - 2
            }
        }
    }

    val lastItemSignature = remember(uiState.timelineItems) {
        val last = uiState.timelineItems.lastOrNull()
        when (last) {
            is TimelineItem.Thinking -> "t:${last.id}:${last.content.length}"
            is TimelineItem.AssistantMarkdown -> "m:${last.id}:${last.markdown.length}"
            is TimelineItem.ToolCall -> "c:${last.id}:${last.status}:${last.inlineDiffs.size}:${last.outputPreview.length}"
            is TimelineItem.UserMessage -> "u:${last.id}"
            is TimelineItem.Notice -> "n:${last.id}"
            null -> "empty"
        }
    }

    LaunchedEffect(uiState.activeThread?.threadId, uiState.timelineItems.size, lastItemSignature) {
        if (uiState.timelineItems.isNotEmpty() && isAtBottom) {
            listState.scrollToItem(uiState.timelineItems.lastIndex)
        }
    }

    ModalNavigationDrawer(
        drawerState = drawerState,
        modifier = modifier,
        drawerContent = {
            SessionsDrawer(
                uiState = uiState,
                onCreateSession = { projectPath ->
                    scope.launch { drawerState.close() }
                    onCreateSession(projectPath)
                },
                onOpenNewSessionSheet = onOpenNewSessionSheet?.let { openSheet ->
                    {
                        scope.launch { drawerState.close() }
                        openSheet()
                    }
                },
                onSelectSession = { threadId ->
                    scope.launch { drawerState.close() }
                    onSelectSession(threadId)
                },
                onRenameSession = onRenameSession,
                onDeleteSession = onDeleteSession,
                onSelectDesktopConversation = { conv ->
                    scope.launch { drawerState.close() }
                    onSelectDesktopConversation(conv)
                },
                onOpenQuotaSheet = {
                    scope.launch { drawerState.close() }
                    onOpenQuotaSheet()
                },
                onOpenSettings = {
                    scope.launch { drawerState.close() }
                    onOpenSettings()
                },
            )
        },
    ) {
        Scaffold(
            containerColor = colors.background,
            contentWindowInsets = WindowInsets(0, 0, 0, 0),
            topBar = {
                WorkspaceTopBar(
                    uiState = uiState,
                    onOpenDrawer = { scope.launch { drawerState.open() } },
                    onOpenQuotaSheet = onOpenQuotaSheet,
                    onOpenDiffScreen = onOpenDiffScreen,
                    onLock = onLock,
                )
            },
        ) { innerPadding ->
            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            ) {
                AnimatedVisibility(visible = !uiState.errorMessage.isNullOrBlank()) {
                    uiState.errorMessage?.let { msg ->
                        WorkspaceErrorBanner(
                            message = msg,
                            onDismiss = onDismissError,
                        )
                    }
                }

                Box(
                    modifier = Modifier
                        .weight(1f)
                        .fillMaxWidth(),
                ) {
                    when {
                        uiState.isLoadingSession && uiState.timelineItems.isEmpty() -> {
                            Box(
                                modifier = Modifier.fillMaxSize(),
                                contentAlignment = Alignment.Center,
                            ) {
                                Column(
                                    horizontalAlignment = Alignment.CenterHorizontally,
                                    verticalArrangement = Arrangement.spacedBy(12.dp),
                                ) {
                                    CircularProgressIndicator(color = colors.accent)
                                    Text(
                                        text = "Sohbet geçmişi yükleniyor...",
                                        style = AgyTypography.bodyMedium,
                                        color = colors.textSecondary,
                                    )
                                }
                            }
                        }

                        uiState.timelineItems.isEmpty() -> {
                            WorkspaceEmptyState(
                                hasActiveThread = uiState.activeThread != null,
                                errorMessage = uiState.errorMessage,
                                projectChip = buildProjectBranchLabel(uiState),
                                onRetryLoad = uiState.activeThread?.let { active ->
                                    { onSelectSession(active.threadId) }
                                },
                                onNewSession = {
                                    if (onOpenNewSessionSheet != null) {
                                        onOpenNewSessionSheet()
                                    } else {
                                        val defaultPath = uiState.activeProject?.path
                                            ?: uiState.projects.firstOrNull()?.path
                                            ?: ""
                                        if (defaultPath.isNotBlank() || uiState.projects.isEmpty()) {
                                            onCreateSession(defaultPath)
                                        } else {
                                            scope.launch { drawerState.open() }
                                        }
                                    }
                                },
                                onOpenSessions = { scope.launch { drawerState.open() } },
                            )
                        }

                        else -> {
                            LazyColumn(
                                state = listState,
                                modifier = Modifier.fillMaxSize(),
                                contentPadding = PaddingValues(
                                    start = 14.dp,
                                    end = 14.dp,
                                    top = 12.dp,
                                    bottom = 14.dp,
                                ),
                                verticalArrangement = Arrangement.spacedBy(12.dp),
                            ) {
                                items(
                                    items = uiState.timelineItems,
                                    key = { it.id },
                                ) { item ->
                                    TimelineItemView(
                                        item = item,
                                        onViewFullDiff = onViewFullDiff,
                                    )
                                }
                            }
                        }
                    }

                    androidx.compose.animation.AnimatedVisibility(
                        visible = uiState.timelineItems.isNotEmpty() && !isAtBottom,
                        enter = fadeIn(),
                        exit = fadeOut(),
                        modifier = Modifier
                            .align(Alignment.BottomCenter)
                            .padding(bottom = 10.dp),
                    ) {
                        Surface(
                            onClick = {
                                scope.launch {
                                    if (uiState.timelineItems.isNotEmpty()) {
                                        listState.animateScrollToItem(uiState.timelineItems.lastIndex)
                                    }
                                }
                            },
                            shape = RoundedCornerShape(999.dp),
                            color = colors.surfaceSecondary,
                            border = BorderStroke(1.dp, colors.border),
                            shadowElevation = 4.dp,
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 6.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.ArrowDownward,
                                    contentDescription = "Aşağı in",
                                    tint = colors.accent,
                                    modifier = Modifier.size(15.dp),
                                )
                                Text(
                                    text = if (uiState.isStreaming) "Canlı akışa in" else "En alta in",
                                    style = AgyTypography.caption,
                                    color = colors.textPrimary,
                                )
                            }
                        }
                    }
                }

                // Pinned interactive approval, swap-retry confirm, or question card above composer
                ApprovalAndQuestionHost(
                    pendingPermission = uiState.pendingPermission,
                    pendingSwapConfirm = uiState.pendingSwapConfirm,
                    pendingQuestion = uiState.pendingQuestion,
                    onRespondPermission = onRespondPermission,
                    onConfirmSwapRetry = onConfirmSwapRetry,
                    onRespondQuestion = onRespondQuestion,
                )

                FloatingComposer(
                    uiState = uiState,
                    onTextChange = onComposerTextChange,
                    onSendOrSteer = onSendOrSteer,
                    onCancelTurn = onCancelTurn,
                    onAttachImage = onAttachImage,
                    onAttachFileRef = onAttachFileRef,
                    onRemoveAttachment = onRemoveAttachment,
                    onSearchWorkspaceFiles = onSearchWorkspaceFiles,
                    onSelectModel = onSelectModel,
                    onSelectEffort = onSelectEffort,
                    onSelectMode = onSelectMode,
                    onError = onError,
                )
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun WorkspaceTopBar(
    uiState: ChatUiState,
    onOpenDrawer: () -> Unit,
    onOpenQuotaSheet: () -> Unit,
    onOpenDiffScreen: () -> Unit,
    onLock: () -> Unit,
) {
    val colors = AgyTheme.colors
    val projectBranchLabel = buildProjectBranchLabel(uiState)
    val sessionTitle = uiState.activeThread?.title?.ifBlank { "Yeni Oturum" } ?: "AgyRemote"

    Column(modifier = Modifier.fillMaxWidth()) {
        TopAppBar(
            colors = TopAppBarDefaults.topAppBarColors(
                containerColor = colors.background,
                titleContentColor = colors.textPrimary,
            ),
            navigationIcon = {
                Box(modifier = Modifier.padding(start = 4.dp)) {
                    IconButton(onClick = onOpenDrawer) {
                        Icon(
                            imageVector = Icons.Rounded.Menu,
                            contentDescription = "Oturumlar Menüsü",
                            tint = colors.textPrimary,
                        )
                    }
                    if (uiState.backgroundApprovalCount > 0) {
                        Box(
                            modifier = Modifier
                                .align(Alignment.TopEnd)
                                .padding(top = 8.dp, end = 8.dp)
                                .size(9.dp)
                                .clip(CircleShape)
                                .background(colors.approvalAmber),
                        )
                    }
                }
            },
            title = {
                Column(
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    if (projectBranchLabel.isNotBlank()) {
                        Surface(
                            shape = RoundedCornerShape(6.dp),
                            color = colors.surfaceSecondary,
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Text(
                                text = projectBranchLabel,
                                style = AgyTypography.codeSmall,
                                color = colors.textSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.padding(horizontal = 6.dp, vertical = 1.dp),
                            )
                        }
                    }
                    Text(
                        text = sessionTitle,
                        style = AgyTypography.bodyMedium,
                        fontWeight = FontWeight.SemiBold,
                        color = colors.textPrimary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            },
            actions = {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                    modifier = Modifier.padding(end = 6.dp),
                ) {
                    // Compact agy-swap account/quota pill
                    Surface(
                        onClick = onOpenQuotaSheet,
                        shape = RoundedCornerShape(999.dp),
                        color = colors.surface,
                        border = BorderStroke(1.dp, colors.border),
                    ) {
                        Row(
                            modifier = Modifier.padding(horizontal = 7.dp, vertical = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(5.dp),
                        ) {
                            QuotaRingGauge(
                                fraction = uiState.activeAccountQuotaFraction,
                                isPro = uiState.activeAccountIsPro,
                                modifier = Modifier.size(16.dp),
                                strokeWidth = 2.5.dp,
                            )
                            Text(
                                text = "%${(uiState.activeAccountQuotaFraction * 100f).roundToInt()}",
                                style = AgyTypography.codeSmall,
                                color = colors.textPrimary,
                            )
                        }
                    }

                    // Git diff badge (+N -M)
                    Surface(
                        onClick = onOpenDiffScreen,
                        shape = RoundedCornerShape(999.dp),
                        color = colors.surface,
                        border = BorderStroke(1.dp, colors.border),
                    ) {
                        Row(
                            modifier = Modifier.padding(horizontal = 7.dp, vertical = 4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Text(
                                text = "+${uiState.dirtyDiffAdded}",
                                style = AgyTypography.codeSmall,
                                color = colors.diffAddFg,
                            )
                            Text(
                                text = "-${uiState.dirtyDiffRemoved}",
                                style = AgyTypography.codeSmall,
                                color = colors.diffDelFg,
                            )
                        }
                    }

                    IconButton(
                        onClick = onLock,
                        modifier = Modifier.size(34.dp),
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Lock,
                            contentDescription = "Çalışma Alanını Kilitle",
                            tint = colors.textSecondary,
                            modifier = Modifier.size(18.dp),
                        )
                    }
                }
            },
        )
        HorizontalDivider(color = colors.border, thickness = 1.dp)
    }
}

@Composable
private fun WorkspaceErrorBanner(
    message: String,
    onDismiss: () -> Unit,
) {
    val colors = AgyTheme.colors
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .background(colors.diffDelBg)
            .padding(horizontal = 14.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(
            imageVector = Icons.Rounded.ErrorOutline,
            contentDescription = null,
            tint = colors.error,
            modifier = Modifier.size(18.dp),
        )
        Text(
            text = message,
            style = AgyTypography.bodyMedium,
            color = colors.diffDelFg,
            modifier = Modifier.weight(1f),
        )
        Icon(
            imageVector = Icons.Rounded.Close,
            contentDescription = "Hatayı Kapat",
            tint = colors.diffDelFg,
            modifier = Modifier
                .size(18.dp)
                .clickable(onClick = onDismiss),
        )
    }
}

@Composable
private fun WorkspaceEmptyState(
    hasActiveThread: Boolean,
    errorMessage: String? = null,
    projectChip: String,
    onRetryLoad: (() -> Unit)? = null,
    onNewSession: () -> Unit,
    onOpenSessions: () -> Unit,
) {
    val colors = AgyTheme.colors
    val isLoadError = hasActiveThread && !errorMessage.isNullOrBlank()
    Box(
        modifier = Modifier
            .fillMaxSize()
            .padding(horizontal = 24.dp),
        contentAlignment = Alignment.Center,
    ) {
        Surface(
            shape = RoundedCornerShape(20.dp),
            color = colors.surface,
            border = BorderStroke(1.dp, colors.border),
            modifier = Modifier.fillMaxWidth(),
        ) {
            Column(
                modifier = Modifier.padding(22.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Box(
                    modifier = Modifier
                        .size(48.dp)
                        .clip(RoundedCornerShape(14.dp))
                        .background(
                            if (isLoadError) colors.error.copy(alpha = 0.14f) else colors.accent.copy(alpha = 0.14f)
                        ),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = if (isLoadError) Icons.Rounded.ErrorOutline else Icons.Rounded.Terminal,
                        contentDescription = null,
                        tint = if (isLoadError) colors.error else colors.accent,
                        modifier = Modifier.size(24.dp),
                    )
                }

                Text(
                    text = when {
                        isLoadError -> "Sohbet Geçmişi Açılamadı"
                        hasActiveThread -> "Oturum Hazır"
                        else -> "Oturum Seçin veya Başlatın"
                    },
                    style = AgyTypography.title,
                    color = colors.textPrimary,
                    textAlign = TextAlign.Center,
                )

                if (projectChip.isNotBlank() && hasActiveThread) {
                    Surface(
                        shape = RoundedCornerShape(8.dp),
                        color = colors.surfaceSecondary,
                        border = BorderStroke(1.dp, colors.border),
                    ) {
                        Text(
                            text = projectChip,
                            style = AgyTypography.codeSmall,
                            color = colors.textSecondary,
                            modifier = Modifier.padding(horizontal = 10.dp, vertical = 4.dp),
                        )
                    }
                }

                Text(
                    text = when {
                        isLoadError -> errorMessage.orEmpty()
                        hasActiveThread -> "Aşağıdaki alandan görevinizi yazın, @dosya ile bağlam ekleyin veya / ile komut seçin."
                        else -> "Antigravity ile uzaktan kodlamak için yeni bir oturum başlatın ya da sol menüden mevcut bir oturumu seçin."
                    },
                    style = AgyTypography.bodyMedium,
                    color = colors.textSecondary,
                    textAlign = TextAlign.Center,
                )

                if (isLoadError && onRetryLoad != null) {
                    Spacer(modifier = Modifier.height(4.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        OutlinedButton(
                            onClick = onOpenSessions,
                            modifier = Modifier.weight(1f),
                            shape = RoundedCornerShape(12.dp),
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.FolderOpen,
                                contentDescription = null,
                                tint = colors.textPrimary,
                                modifier = Modifier.size(16.dp),
                            )
                            Spacer(modifier = Modifier.width(6.dp))
                            Text("Oturumlar", style = AgyTypography.label, color = colors.textPrimary)
                        }
                        Button(
                            onClick = onRetryLoad,
                            modifier = Modifier.weight(1f),
                            shape = RoundedCornerShape(12.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = colors.accent,
                                contentColor = colors.onAccent,
                            ),
                        ) {
                            Text("Tekrar Dene", style = AgyTypography.label)
                        }
                    }
                } else if (!hasActiveThread) {
                    Spacer(modifier = Modifier.height(4.dp))
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        OutlinedButton(
                            onClick = onOpenSessions,
                            modifier = Modifier.weight(1f),
                            shape = RoundedCornerShape(12.dp),
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.FolderOpen,
                                contentDescription = null,
                                tint = colors.textPrimary,
                                modifier = Modifier.size(16.dp),
                            )
                            Spacer(modifier = Modifier.width(6.dp))
                            Text("Oturumlar", style = AgyTypography.label, color = colors.textPrimary)
                        }
                        Button(
                            onClick = onNewSession,
                            modifier = Modifier.weight(1f),
                            shape = RoundedCornerShape(12.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = colors.accent,
                                contentColor = colors.onAccent,
                            ),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Add,
                                contentDescription = null,
                                modifier = Modifier.size(16.dp),
                            )
                            Spacer(modifier = Modifier.width(6.dp))
                            Text("Yeni Oturum", style = AgyTypography.label)
                        }
                    }
                }
            }
        }
    }
}

private fun buildProjectBranchLabel(uiState: ChatUiState): String {
    val projectName = uiState.activeProject?.name?.ifBlank { null }
        ?: uiState.activeThread?.projectPath?.substringAfterLast('/')?.ifBlank { null }
        ?: return ""
    val branch = uiState.activeProject?.gitBranch?.trim().orEmpty()
    return if (branch.isNotEmpty()) "$projectName · $branch" else projectName
}
