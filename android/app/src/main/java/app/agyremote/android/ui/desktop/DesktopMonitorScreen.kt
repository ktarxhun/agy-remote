package app.agyremote.android.ui.desktop

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Build
import androidx.compose.material.icons.rounded.Computer
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Psychology
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.agyremote.android.net.DesktopConversation
import app.agyremote.android.net.DesktopTranscriptParams
import app.agyremote.android.net.DesktopTranscriptResult
import app.agyremote.android.net.RpcEvent
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.TranscriptEntry
import app.agyremote.android.ui.chat.AssistantMarkdownBlock
import app.agyremote.android.ui.chat.ChatRpcTransport
import app.agyremote.android.ui.chat.TimelineItem
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/**
 * Live read-only monitor for Antigravity 2.0 desktop conversations (brain transcript.jsonl).
 * Loads initial history via desktop.transcript, updates live on desktop.update push events,
 * and offers a 1-tap shortcut to open a new bidirectional agy ACP session.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DesktopMonitorScreen(
    conversation: DesktopConversation,
    transport: ChatRpcTransport,
    onBack: () -> Unit,
    onOpenNewAgySession: () -> Unit,
) {
    val colors = AgyTheme.colors
    val scope = rememberCoroutineScope()
    val listState = rememberLazyListState()
    val json = remember {
        Json {
            ignoreUnknownKeys = true
            encodeDefaults = true
            coerceInputValues = true
        }
    }

    var entries by remember(conversation.id) { mutableStateOf<List<TranscriptEntry>>(emptyList()) }
    var isActiveLive by remember(conversation.id) { mutableStateOf(conversation.active) }
    var isLoading by remember(conversation.id) { mutableStateOf(true) }
    var errorMessage by remember(conversation.id) { mutableStateOf<String?>(null) }
    var hasInitialScrolled by remember(conversation.id) { mutableStateOf(false) }

    fun loadTranscript() {
        scope.launch {
            isLoading = true
            errorMessage = null
            val params = DesktopTranscriptParams(convId = conversation.id, afterStep = -1)
            transport.rpc(RpcMethod.DESKTOP_TRANSCRIPT, json.encodeToJsonElement(params))
                .onSuccess { elem ->
                    runCatching {
                        json.decodeFromJsonElement(DesktopTranscriptResult.serializer(), elem)
                    }.onSuccess { res ->
                        entries = res.entries.sortedBy { it.stepIndex }
                    }.onFailure { err ->
                        errorMessage = "Transkript verisi okunamadı: ${err.message ?: "biçim hatası"}"
                    }
                    isLoading = false
                }
                .onFailure { err ->
                    errorMessage = err.message ?: "Masaüstü transkripti yüklenemedi"
                    isLoading = false
                }
        }
    }

    LaunchedEffect(conversation.id) {
        loadTranscript()
    }

    LaunchedEffect(conversation.id) {
        transport.events.collect { rpcEvent ->
            if (rpcEvent is RpcEvent.DesktopUpdate && rpcEvent.update.convId == conversation.id) {
                val incoming = rpcEvent.update.entry
                isActiveLive = !rpcEvent.update.turnFinished
                val updated = entries.toMutableList()
                val existingIdx = updated.indexOfFirst { it.stepIndex == incoming.stepIndex }
                if (existingIdx >= 0) {
                    updated[existingIdx] = incoming
                } else {
                    updated += incoming
                    updated.sortBy { it.stepIndex }
                }
                entries = updated
            }
        }
    }

    LaunchedEffect(entries.size) {
        if (entries.isNotEmpty()) {
            if (!hasInitialScrolled) {
                hasInitialScrolled = true
                listState.scrollToItem(entries.lastIndex)
            } else {
                listState.animateScrollToItem(entries.lastIndex)
            }
        }
    }

    Scaffold(
        containerColor = colors.background,
        topBar = {
            Column {
                TopAppBar(
                    colors = TopAppBarDefaults.topAppBarColors(
                        containerColor = colors.background,
                        titleContentColor = colors.textPrimary,
                    ),
                    navigationIcon = {
                        IconButton(onClick = onBack) {
                            Icon(
                                imageVector = Icons.AutoMirrored.Rounded.ArrowBack,
                                contentDescription = "Geri",
                                tint = colors.textPrimary,
                            )
                        }
                    },
                    title = {
                        Column {
                            Text(
                                text = conversation.title.ifBlank { "Masaüstü Oturumu" },
                                style = AgyTypography.title,
                                color = colors.textPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                Box(
                                    modifier = Modifier
                                        .size(7.dp)
                                        .clip(CircleShape)
                                        .background(if (isActiveLive) colors.running else colors.textMuted),
                                )
                                Text(
                                    text = if (isActiveLive) "Canlı izleniyor" else "Beklemede",
                                    style = AgyTypography.caption,
                                    color = colors.textMuted,
                                )
                            }
                        }
                    },
                    actions = {
                        IconButton(onClick = { loadTranscript() }) {
                            Icon(
                                imageVector = Icons.Rounded.Refresh,
                                contentDescription = "Yenile",
                                tint = colors.textSecondary,
                            )
                        }
                    },
                )
                HorizontalDivider(color = colors.border, thickness = 1.dp)
            }
        },
        bottomBar = {
            Surface(
                color = colors.surface,
                border = BorderStroke(1.dp, colors.border),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .navigationBarsPadding()
                        .padding(horizontal = 16.dp, vertical = 10.dp),
                ) {
                    Button(
                        onClick = onOpenNewAgySession,
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(46.dp),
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
                        Text(
                            text = "Bu projede yeni agy oturumu aç",
                            style = AgyTypography.label,
                        )
                    }
                }
            }
        },
    ) { innerPadding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
        ) {
            // Read-only top banner
            Surface(
                color = colors.surfaceSecondary,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 14.dp, vertical = 9.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Visibility,
                        contentDescription = null,
                        tint = colors.approvalAmber,
                        modifier = Modifier.size(16.dp),
                    )
                    Text(
                        text = "Masaüstü Antigravity oturumu (salt okunur)",
                        style = AgyTypography.label,
                        color = colors.textPrimary,
                    )
                }
            }
            HorizontalDivider(color = colors.border, thickness = 1.dp)

            when {
                isLoading && entries.isEmpty() -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator(color = colors.accent)
                    }
                }
                !errorMessage.isNullOrBlank() && entries.isEmpty() -> {
                    Box(
                        modifier = Modifier
                            .fillMaxSize()
                            .padding(24.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Text(errorMessage!!, style = AgyTypography.bodyMedium, color = colors.error)
                            TextButton(onClick = { loadTranscript() }) {
                                Text("Tekrar Dene", color = colors.accent)
                            }
                        }
                    }
                }
                entries.isEmpty() -> {
                    Box(
                        modifier = Modifier
                            .fillMaxSize()
                            .padding(24.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Computer,
                                contentDescription = null,
                                tint = colors.textMuted,
                                modifier = Modifier.size(32.dp),
                            )
                            Text(
                                text = "Henüz transkript adımı yok",
                                style = AgyTypography.title,
                                color = colors.textPrimary,
                            )
                        }
                    }
                }
                else -> {
                    LazyColumn(
                        state = listState,
                        modifier = Modifier.fillMaxSize(),
                        contentPadding = PaddingValues(14.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        itemsIndexed(
                            items = entries,
                            key = { idx, item -> "${conversation.id}_${idx}_${item.stepIndex}" }
                        ) { _, entry ->
                            DesktopTranscriptCard(entry = entry)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun DesktopTranscriptCard(entry: TranscriptEntry) {
    val colors = AgyTheme.colors
    var thinkingExpanded by remember(entry.stepIndex) { mutableStateOf(false) }

    val isUser = entry.source.startsWith("USER", ignoreCase = true) ||
        entry.type.startsWith("USER", ignoreCase = true)
    val badgeLabel = when {
        isUser -> "Kullanıcı"
        entry.type.isNotBlank() -> entry.type
        entry.source.isNotBlank() -> entry.source
        else -> "Adım ${entry.stepIndex}"
    }
    val badgeColor = if (isUser) colors.accent else colors.textSecondary

    Surface(
        shape = RoundedCornerShape(14.dp),
        color = if (isUser) colors.surfaceSecondary else colors.surface,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(12.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "#${entry.stepIndex}",
                        style = AgyTypography.codeSmall,
                        color = colors.textMuted,
                    )
                    Text(
                        text = badgeLabel,
                        style = AgyTypography.label,
                        fontWeight = FontWeight.SemiBold,
                        color = badgeColor,
                    )
                    if (entry.model.isNotBlank()) {
                        Text(
                            text = entry.model,
                            style = AgyTypography.caption,
                            color = colors.textMuted,
                        )
                    }
                }
                if (entry.status.isNotBlank()) {
                    Text(
                        text = entry.status,
                        style = AgyTypography.caption,
                        color = colors.textMuted,
                    )
                }
            }

            if (entry.thinking.isNotBlank()) {
                Surface(
                    shape = RoundedCornerShape(10.dp),
                    color = colors.background,
                    border = BorderStroke(1.dp, colors.border),
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable { thinkingExpanded = !thinkingExpanded },
                ) {
                    Column(modifier = Modifier.padding(10.dp)) {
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
                                    imageVector = Icons.Rounded.Psychology,
                                    contentDescription = null,
                                    tint = colors.accent,
                                    modifier = Modifier.size(15.dp),
                                )
                                Text(
                                    text = "Düşünme Süreci",
                                    style = AgyTypography.caption,
                                    color = colors.textSecondary,
                                )
                            }
                            Icon(
                                imageVector = if (thinkingExpanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                                contentDescription = null,
                                tint = colors.textMuted,
                                modifier = Modifier.size(16.dp),
                            )
                        }
                        AnimatedVisibility(visible = thinkingExpanded) {
                            Text(
                                text = entry.thinking,
                                style = AgyTypography.bodyMedium,
                                color = colors.textSecondary,
                                modifier = Modifier.padding(top = 6.dp),
                            )
                        }
                    }
                }
            }

            if (entry.toolCalls.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    entry.toolCalls.forEach { tc ->
                        val tcName = runCatching {
                            val obj: JsonObject = tc.jsonObject
                            obj["name"]?.jsonPrimitive?.contentOrNull
                                ?: obj["title"]?.jsonPrimitive?.contentOrNull
                                ?: obj["tool"]?.jsonPrimitive?.contentOrNull
                        }.getOrNull().orEmpty().ifBlank { tc.toString().take(80) }

                        Surface(
                            shape = RoundedCornerShape(8.dp),
                            color = colors.background,
                            border = BorderStroke(1.dp, colors.border),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Build,
                                    contentDescription = null,
                                    tint = colors.textSecondary,
                                    modifier = Modifier.size(14.dp),
                                )
                                Text(
                                    text = tcName,
                                    style = AgyTypography.codeSmall,
                                    color = colors.textPrimary,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                }
            }

            if (entry.content.isNotBlank()) {
                AssistantMarkdownBlock(
                    item = TimelineItem.AssistantMarkdown(
                        id = "desk_${entry.stepIndex}",
                        markdown = entry.content,
                        isStreaming = false,
                    )
                )
            }

            if (entry.truncatedFields.isNotEmpty()) {
                Text(
                    text = "Kısaltılmış alanlar: ${entry.truncatedFields.joinToString(", ")}",
                    style = AgyTypography.caption,
                    color = colors.approvalAmber,
                )
            }
        }
    }
}
