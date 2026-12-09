package app.agyremote.android.ui.diff

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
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
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.WrapText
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
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.agyremote.android.net.ChangedFile
import app.agyremote.android.net.GitDiffParams
import app.agyremote.android.net.GitDiffResult
import app.agyremote.android.net.GitStatusParams
import app.agyremote.android.net.GitStatusResult
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.ui.chat.ChatRpcTransport
import app.agyremote.android.ui.chat.InlineDiffData
import app.agyremote.android.ui.skia.DiffGutterCanvas
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.encodeToJsonElement

/**
 * Full-screen Git Diff browser & unified diff reader.
 * Supports listing modified files via git.status and reading per-file diffs via git.diff,
 * or jumping directly into an inline diff from the workspace timeline.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DiffScreen(
    projectPath: String,
    transport: ChatRpcTransport,
    initialInlineDiff: InlineDiffData? = null,
    onBack: () -> Unit,
) {
    val colors = AgyTheme.colors
    val scope = rememberCoroutineScope()
    val json = remember {
        Json {
            ignoreUnknownKeys = true
            encodeDefaults = true
        }
    }

    var changedFiles by remember { mutableStateOf<List<ChangedFile>>(emptyList()) }
    var isLoadingList by remember { mutableStateOf(false) }
    var listError by remember { mutableStateOf<String?>(null) }

    var selectedFilePath by remember { mutableStateOf(initialInlineDiff?.path) }
    var parsedDiff by remember {
        mutableStateOf(
            initialInlineDiff?.let { inline ->
                val raw = inline.unifiedDiff.ifBlank {
                    buildFallbackUnifiedDiff(inline)
                }
                if (raw.isNotBlank()) {
                    DiffParser.parseUnified(path = inline.path, unifiedDiff = raw)
                } else {
                    null
                }
            }
        )
    }
    var isLoadingDiff by remember { mutableStateOf(false) }
    var diffError by remember { mutableStateOf<String?>(null) }
    var softWrap by remember { mutableStateOf(false) }

    fun loadFileList() {
        if (projectPath.isBlank()) {
            listError = "Aktif proje yolu bulunamadı"
            return
        }
        scope.launch {
            isLoadingList = true
            listError = null
            transport.rpc(RpcMethod.GIT_STATUS, json.encodeToJsonElement(GitStatusParams(projectPath)))
                .onSuccess { elem ->
                    val res = runCatching {
                        json.decodeFromJsonElement(GitStatusResult.serializer(), elem)
                    }.getOrNull()
                    changedFiles = res?.files.orEmpty()
                    isLoadingList = false
                }
                .onFailure { err ->
                    listError = err.message ?: "Git durumu alınamadı"
                    isLoadingList = false
                }
        }
    }

    fun openFileDiff(relPath: String) {
        selectedFilePath = relPath
        if (projectPath.isBlank()) return
        scope.launch {
            isLoadingDiff = true
            diffError = null
            transport.rpc(
                RpcMethod.GIT_DIFF,
                json.encodeToJsonElement(GitDiffParams(projectPath = projectPath, relFile = relPath))
            ).onSuccess { elem ->
                val res = runCatching {
                    json.decodeFromJsonElement(GitDiffResult.serializer(), elem)
                }.getOrNull()
                if (res != null) {
                    parsedDiff = DiffParser.parse(res.diff)
                }
                isLoadingDiff = false
            }.onFailure { err ->
                diffError = err.message ?: "Diff içeriği yüklenemedi"
                isLoadingDiff = false
            }
        }
    }

    LaunchedEffect(projectPath) {
        loadFileList()
        if (initialInlineDiff != null && parsedDiff == null && projectPath.isNotBlank()) {
            openFileDiff(initialInlineDiff.path)
        }
    }

    val showingReader = selectedFilePath != null

    fun closeReaderToList() {
        selectedFilePath = null
        parsedDiff = null
        diffError = null
    }

    BackHandler(enabled = showingReader && initialInlineDiff == null) {
        closeReaderToList()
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
                        IconButton(
                            onClick = {
                                if (showingReader && initialInlineDiff == null) {
                                    closeReaderToList()
                                } else {
                                    onBack()
                                }
                            },
                        ) {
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
                                text = selectedFilePath?.substringAfterLast('/')?.ifBlank { "Değişiklikler" }
                                    ?: "Git Değişiklikleri",
                                style = AgyTypography.title,
                                color = colors.textPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = selectedFilePath ?: projectPath.substringAfterLast('/').ifBlank { "Proje" },
                                style = AgyTypography.codeSmall,
                                color = colors.textMuted,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    },
                    actions = {
                        if (showingReader) {
                            IconButton(onClick = { softWrap = !softWrap }) {
                                Icon(
                                    imageVector = Icons.Rounded.WrapText,
                                    contentDescription = if (softWrap) "Yatay Kaydırma" else "Satır Sar",
                                    tint = if (softWrap) colors.accent else colors.textSecondary,
                                )
                            }
                        } else {
                            IconButton(onClick = { loadFileList() }) {
                                Icon(
                                    imageVector = Icons.Rounded.Refresh,
                                    contentDescription = "Yenile",
                                    tint = colors.textSecondary,
                                )
                            }
                        }
                    },
                )
                HorizontalDivider(color = colors.border, thickness = 1.dp)
            }
        },
    ) { innerPadding ->
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .navigationBarsPadding(),
        ) {
            if (!showingReader) {
                DiffFileListContent(
                    files = changedFiles,
                    isLoading = isLoadingList,
                    errorMessage = listError,
                    onRetry = { loadFileList() },
                    onSelectFile = { file -> openFileDiff(file.path) },
                )
            } else {
                UnifiedDiffReaderContent(
                    parsedDiff = parsedDiff,
                    isLoading = isLoadingDiff,
                    errorMessage = diffError,
                    softWrap = softWrap,
                    onRetry = { selectedFilePath?.let { openFileDiff(it) } },
                )
            }
        }
    }
}

@Composable
private fun DiffFileListContent(
    files: List<ChangedFile>,
    isLoading: Boolean,
    errorMessage: String?,
    onRetry: () -> Unit,
    onSelectFile: (ChangedFile) -> Unit,
) {
    val colors = AgyTheme.colors

    when {
        isLoading && files.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator(color = colors.accent)
            }
        }
        !errorMessage.isNullOrBlank() && files.isEmpty() -> {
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
                    Text(errorMessage, style = AgyTypography.bodyMedium, color = colors.error)
                    TextButton(onClick = onRetry) {
                        Text("Tekrar Dene", color = colors.accent)
                    }
                }
            }
        }
        files.isEmpty() -> {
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
                        imageVector = Icons.Rounded.Description,
                        contentDescription = null,
                        tint = colors.textMuted,
                        modifier = Modifier.size(32.dp),
                    )
                    Text(
                        text = "Çalışma ağacında değişiklik yok",
                        style = AgyTypography.title,
                        color = colors.textPrimary,
                    )
                    Text(
                        text = "Tüm dosyalar temiz görünüyor.",
                        style = AgyTypography.bodyMedium,
                        color = colors.textSecondary,
                    )
                }
            }
        }
        else -> {
            val totalAdd = files.sumOf { it.added }
            val totalDel = files.sumOf { it.removed }
            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(14.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                item(key = "summary") {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(bottom = 4.dp),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = "${files.size} değiştirilen dosya",
                            style = AgyTypography.label,
                            color = colors.textSecondary,
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            Text(
                                text = "+$totalAdd",
                                style = AgyTypography.codeSmall,
                                color = colors.diffAddFg,
                            )
                            Text(
                                text = "-$totalDel",
                                style = AgyTypography.codeSmall,
                                color = colors.diffDelFg,
                            )
                        }
                    }
                }
                items(files, key = { it.path }) { file ->
                    ChangedFileRow(file = file, onClick = { onSelectFile(file) })
                }
            }
        }
    }
}

@Composable
private fun ChangedFileRow(
    file: ChangedFile,
    onClick: () -> Unit,
) {
    val colors = AgyTheme.colors
    val statusCode = when {
        file.untracked -> "U"
        file.status.isNotBlank() -> file.status.take(2).uppercase()
        else -> "M"
    }
    val statusColor = when (statusCode) {
        "A", "U" -> colors.diffAddFg
        "D" -> colors.diffDelFg
        else -> colors.approvalAmber
    }

    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(12.dp),
        color = colors.surface,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 12.dp, vertical = 11.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Surface(
                shape = RoundedCornerShape(6.dp),
                color = statusColor.copy(alpha = 0.14f),
                border = BorderStroke(1.dp, statusColor.copy(alpha = 0.4f)),
            ) {
                Text(
                    text = statusCode,
                    style = AgyTypography.codeSmall,
                    fontWeight = FontWeight.Bold,
                    color = statusColor,
                    modifier = Modifier.padding(horizontal = 6.dp, vertical = 2.dp),
                )
            }

            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = file.path.substringAfterLast('/'),
                    style = AgyTypography.bodyMedium,
                    fontWeight = FontWeight.Medium,
                    color = colors.textPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                val parent = file.path.substringBeforeLast('/', "")
                if (parent.isNotEmpty()) {
                    Text(
                        text = parent,
                        style = AgyTypography.codeSmall,
                        color = colors.textMuted,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }

            if (file.binary) {
                Text(
                    text = "binary",
                    style = AgyTypography.codeSmall,
                    color = colors.textMuted,
                )
            } else {
                Column(
                    horizontalAlignment = Alignment.End,
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                        Text(
                            text = "+${file.added}",
                            style = AgyTypography.codeSmall,
                            color = colors.diffAddFg,
                        )
                        Text(
                            text = "-${file.removed}",
                            style = AgyTypography.codeSmall,
                            color = colors.diffDelFg,
                        )
                    }
                    DiffGutterCanvas(
                        added = file.added,
                        removed = file.removed,
                        modifier = Modifier.size(width = 38.dp, height = 6.dp),
                    )
                }
            }
        }
    }
}

@Composable
private fun UnifiedDiffReaderContent(
    parsedDiff: ParsedDiff?,
    isLoading: Boolean,
    errorMessage: String?,
    softWrap: Boolean,
    onRetry: () -> Unit,
) {
    val colors = AgyTheme.colors
    val hScroll = rememberScrollState()

    when {
        isLoading && parsedDiff == null -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator(color = colors.accent)
            }
        }
        !errorMessage.isNullOrBlank() && parsedDiff == null -> {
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
                    Text(errorMessage, style = AgyTypography.bodyMedium, color = colors.error)
                    TextButton(onClick = onRetry) {
                        Text("Tekrar Dene", color = colors.accent)
                    }
                }
            }
        }
        parsedDiff == null -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Text("Diff verisi bulunamadı", style = AgyTypography.bodyMedium, color = colors.textMuted)
            }
        }
        else -> {
            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(12.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                item(key = "diff_stats") {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            DiffGutterCanvas(
                                added = parsedDiff.addedCount,
                                removed = parsedDiff.removedCount,
                                modifier = Modifier.size(width = 40.dp, height = 7.dp),
                            )
                            Text(
                                text = "+${parsedDiff.addedCount} / -${parsedDiff.removedCount}",
                                style = AgyTypography.codeSmall,
                                color = colors.textSecondary,
                            )
                        }
                        Text(
                            text = if (softWrap) "Satır sarma açık" else "Yatay kaydırma",
                            style = AgyTypography.caption,
                            color = colors.textMuted,
                        )
                    }
                }

                parsedDiff.bannerMessage?.let { banner ->
                    item(key = "diff_banner") {
                        Surface(
                            shape = RoundedCornerShape(10.dp),
                            color = colors.approvalAmber.copy(alpha = 0.14f),
                            border = BorderStroke(1.dp, colors.approvalAmber.copy(alpha = 0.45f)),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(8.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Info,
                                    contentDescription = null,
                                    tint = colors.approvalAmber,
                                    modifier = Modifier.size(18.dp),
                                )
                                Text(
                                    text = banner,
                                    style = AgyTypography.bodyMedium,
                                    color = colors.textPrimary,
                                )
                            }
                        }
                    }
                }

                if (!parsedDiff.isBinary && parsedDiff.hunks.isEmpty()) {
                    item(key = "empty_hunks") {
                        Surface(
                            shape = RoundedCornerShape(12.dp),
                            color = colors.surface,
                            border = BorderStroke(1.dp, colors.border),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(
                                text = "Bu dosya için satır düzeyinde metin diff bulunamadı.",
                                style = AgyTypography.bodyMedium,
                                color = colors.textMuted,
                                modifier = Modifier.padding(16.dp),
                            )
                        }
                    }
                } else {
                    itemsIndexed(parsedDiff.hunks, key = { idx, hunk -> "${idx}_${hunk.header}" }) { _, hunk ->
                        DiffHunkCard(
                            hunk = hunk,
                            softWrap = softWrap,
                            horizontalScrollState = hScroll,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun DiffHunkCard(
    hunk: DiffHunk,
    softWrap: Boolean,
    horizontalScrollState: androidx.compose.foundation.ScrollState,
) {
    val colors = AgyTheme.colors
    val clipboard = LocalClipboardManager.current
    var copied by remember { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1800L)
            copied = false
        }
    }

    Surface(
        shape = RoundedCornerShape(12.dp),
        color = colors.surface,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.fillMaxWidth()) {
            // Hunk header with Copy Hunk button
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.surfaceSecondary)
                    .padding(horizontal = 10.dp, vertical = 7.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = hunk.header,
                    style = AgyTypography.codeSmall,
                    color = colors.accent,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                Spacer(modifier = Modifier.width(8.dp))
                Row(
                    modifier = Modifier
                        .clip(RoundedCornerShape(6.dp))
                        .clickable {
                            clipboard.setText(AnnotatedString(hunk.copyableContent()))
                            copied = true
                        }
                        .padding(horizontal = 6.dp, vertical = 3.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    Icon(
                        imageVector = if (copied) Icons.Rounded.Check else Icons.Rounded.ContentCopy,
                        contentDescription = "Blok Kopyala",
                        tint = if (copied) colors.success else colors.textSecondary,
                        modifier = Modifier.size(13.dp),
                    )
                    Text(
                        text = if (copied) "Kopyalandı" else "Kopyala",
                        style = AgyTypography.caption,
                        color = if (copied) colors.success else colors.textSecondary,
                    )
                }
            }

            HorizontalDivider(color = colors.border, thickness = 1.dp)

            val contentModifier = if (softWrap) {
                Modifier.fillMaxWidth()
            } else {
                Modifier
                    .fillMaxWidth()
                    .horizontalScroll(horizontalScrollState)
            }

            SelectionContainer {
                Column(modifier = contentModifier.padding(vertical = 4.dp)) {
                    hunk.lines.drop(1).forEach { line ->
                        DiffCodeLineRow(line = line, softWrap = softWrap)
                    }
                }
            }
        }
    }
}

@Composable
private fun DiffCodeLineRow(
    line: DiffLine,
    softWrap: Boolean,
) {
    val colors = AgyTheme.colors
    val (bgColor, fgColor) = when (line.kind) {
        DiffLineKind.ADDED -> colors.diffAddBg to colors.diffAddFg
        DiffLineKind.REMOVED -> colors.diffDelBg to colors.diffDelFg
        DiffLineKind.HUNK_HEADER -> colors.surfaceSecondary to colors.accent
        DiffLineKind.FILE_HEADER -> Color.Transparent to colors.textMuted
        DiffLineKind.CONTEXT -> Color.Transparent to colors.textPrimary
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .background(bgColor)
            .padding(horizontal = 8.dp, vertical = 1.5.dp),
        verticalAlignment = Alignment.Top,
    ) {
        Text(
            text = line.oldLineNumber?.toString().orEmpty(),
            style = AgyTypography.codeSmall,
            color = colors.textMuted,
            textAlign = TextAlign.End,
            modifier = Modifier.width(34.dp),
        )
        Spacer(modifier = Modifier.width(4.dp))
        Text(
            text = line.newLineNumber?.toString().orEmpty(),
            style = AgyTypography.codeSmall,
            color = colors.textMuted,
            textAlign = TextAlign.End,
            modifier = Modifier.width(34.dp),
        )
        Spacer(modifier = Modifier.width(8.dp))
        Text(
            text = line.text,
            style = AgyTypography.codeSmall,
            color = fgColor,
            softWrap = softWrap,
            maxLines = if (softWrap) Int.MAX_VALUE else 1,
        )
    }
}

private fun buildFallbackUnifiedDiff(inline: InlineDiffData): String {
    if (inline.oldText.isEmpty() && inline.newText.isEmpty()) return ""
    val oldLines = if (inline.oldText.isEmpty()) emptyList() else inline.oldText.lines()
    val newLines = if (inline.newText.isEmpty()) emptyList() else inline.newText.lines()
    return buildString {
        appendLine("@@ -1,${oldLines.size} +1,${newLines.size} @@")
        oldLines.forEach { appendLine("-$it") }
        newLines.forEach { appendLine("+$it") }
    }
}
