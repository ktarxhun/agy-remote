package app.agyremote.android.ui.chat

import android.graphics.BitmapFactory
import android.util.Base64
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AttachFile
import androidx.compose.material.icons.rounded.Build
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Extension
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Psychology
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.SwapHoriz
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import app.agyremote.android.ui.skia.DiffGutterCanvas
import app.agyremote.android.ui.skia.thinkingShimmerBorder
import app.agyremote.android.ui.theme.AgyColors
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import app.agyremote.android.ui.theme.JetBrainsMonoFamily
import coil.compose.AsyncImage
import kotlinx.coroutines.delay

@Composable
fun TimelineItemView(
    item: TimelineItem,
    onViewFullDiff: (InlineDiffData) -> Unit,
) {
    when (item) {
        is TimelineItem.UserMessage -> UserMessageCard(item)
        is TimelineItem.Thinking -> ThinkingCard(item)
        is TimelineItem.ToolCall -> ToolCallCard(item = item, onViewFullDiff = onViewFullDiff)
        is TimelineItem.AssistantMarkdown -> AssistantMarkdownBlock(item)
        is TimelineItem.Notice -> TimelineNoticeBanner(item)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun UserMessageCard(item: TimelineItem.UserMessage) {
    val colors = AgyTheme.colors
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.End,
    ) {
        Surface(
            shape = RoundedCornerShape(16.dp),
            color = colors.surfaceSecondary,
            border = BorderStroke(1.dp, colors.border),
            modifier = Modifier.widthIn(max = 340.dp),
        ) {
            Column(
                modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (item.isSteering) {
                    Surface(
                        shape = RoundedCornerShape(999.dp),
                        color = colors.accent.copy(alpha = 0.16f),
                    ) {
                        Text(
                            text = "Anlık Yönlendirme",
                            style = AgyTypography.caption,
                            color = colors.accent,
                            modifier = Modifier.padding(horizontal = 8.dp, vertical = 2.dp),
                        )
                    }
                }

                val imageAttachments = item.attachments.filterIsInstance<ComposerAttachment.Image>()
                if (imageAttachments.isNotEmpty()) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        imageAttachments.forEach { img ->
                            AttachmentImageThumb(image = img)
                        }
                    }
                }

                val fileAttachments = item.attachments.filterIsInstance<ComposerAttachment.FileRef>()
                if (fileAttachments.isNotEmpty()) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        fileAttachments.forEach { file ->
                            Surface(
                                shape = RoundedCornerShape(8.dp),
                                color = colors.surface,
                                border = BorderStroke(1.dp, colors.border),
                            ) {
                                Row(
                                    modifier = Modifier.padding(horizontal = 8.dp, vertical = 4.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                                ) {
                                    Icon(
                                        imageVector = Icons.Rounded.AttachFile,
                                        contentDescription = null,
                                        tint = colors.accent,
                                        modifier = Modifier.size(13.dp),
                                    )
                                    Text(
                                        text = "@${file.name}",
                                        style = AgyTypography.codeSmall,
                                        color = colors.textPrimary,
                                    )
                                }
                            }
                        }
                    }
                }

                if (item.text.isNotBlank()) {
                    SelectionContainer {
                        Text(
                            text = item.text,
                            style = AgyTypography.body,
                            color = colors.textPrimary,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun AttachmentImageThumb(image: ComposerAttachment.Image) {
    val colors = AgyTheme.colors
    val modifier = Modifier
        .size(84.dp)
        .clip(RoundedCornerShape(10.dp))
        .border(1.dp, colors.border, RoundedCornerShape(10.dp))

    if (!image.previewUri.isNullOrBlank()) {
        AsyncImage(
            model = image.previewUri,
            contentDescription = image.name,
            contentScale = ContentScale.Crop,
            modifier = modifier,
        )
    } else {
        val bitmap = remember(image.dataBase64) {
            runCatching {
                val bytes = Base64.decode(image.dataBase64, Base64.DEFAULT)
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.asImageBitmap()
            }.getOrNull()
        }
        if (bitmap != null) {
            Image(
                bitmap = bitmap,
                contentDescription = image.name,
                contentScale = ContentScale.Crop,
                modifier = modifier,
            )
        }
    }
}

@Composable
fun ThinkingCard(item: TimelineItem.Thinking) {
    val colors = AgyTheme.colors
    var expanded by rememberSaveable(item.id) { mutableStateOf(false) }
    var elapsedMs by remember(item.id, item.startedAtMs, item.finishedAtMs, item.isStreaming) {
        mutableLongStateOf(
            if (item.isStreaming) {
                (System.currentTimeMillis() - item.startedAtMs).coerceAtLeast(0L)
            } else {
                ((item.finishedAtMs ?: item.startedAtMs) - item.startedAtMs).coerceAtLeast(0L)
            }
        )
    }

    LaunchedEffect(item.id, item.isStreaming) {
        if (item.isStreaming) {
            while (true) {
                elapsedMs = (System.currentTimeMillis() - item.startedAtMs).coerceAtLeast(0L)
                delay(500L)
            }
        } else {
            elapsedMs = ((item.finishedAtMs ?: item.startedAtMs) - item.startedAtMs).coerceAtLeast(0L)
        }
    }

    val secondsText = String.format("%.1fs", elapsedMs / 1000f)

    Box(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(14.dp))
            .background(colors.surface)
            .thinkingShimmerBorder(active = item.isStreaming, cornerRadius = 14.dp)
            .clickable { expanded = !expanded }
            .padding(horizontal = 12.dp, vertical = 10.dp),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    modifier = Modifier.weight(1f),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Psychology,
                        contentDescription = null,
                        tint = if (item.isStreaming) colors.accent else colors.textSecondary,
                        modifier = Modifier.size(17.dp),
                    )
                    Text(
                        text = if (item.isStreaming) "Düşünüyor..." else "Düşünme Süreci",
                        style = AgyTypography.label,
                        color = if (item.isStreaming) colors.textPrimary else colors.textSecondary,
                    )
                    Surface(
                        shape = RoundedCornerShape(999.dp),
                        color = colors.surfaceSecondary,
                    ) {
                        Text(
                            text = secondsText,
                            style = AgyTypography.codeSmall,
                            color = colors.textMuted,
                            modifier = Modifier.padding(horizontal = 7.dp, vertical = 2.dp),
                        )
                    }
                }
                Icon(
                    imageVector = if (expanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                    contentDescription = null,
                    tint = colors.textMuted,
                    modifier = Modifier.size(18.dp),
                )
            }

            AnimatedVisibility(visible = expanded) {
                SelectionContainer {
                    Text(
                        text = item.content.trim(),
                        style = AgyTypography.bodyMedium,
                        color = colors.textSecondary,
                    )
                }
            }
        }
    }
}

@Composable
fun ToolCallCard(
    item: TimelineItem.ToolCall,
    onViewFullDiff: (InlineDiffData) -> Unit,
) {
    val colors = AgyTheme.colors
    var expanded by rememberSaveable(item.id) { mutableStateOf(false) }

    val (statusLabel, statusColor) = when (item.status.lowercase()) {
        "running", "pending", "in_progress" -> "Çalışıyor" to colors.running
        "failed", "error" -> "Hata" to colors.error
        else -> "Tamamlandı" to colors.success
    }

    val durationText = item.durationMs?.let { ms ->
        if (ms >= 1000L) String.format("%.1fs", ms / 1000f) else "${ms}ms"
    }

    Surface(
        shape = RoundedCornerShape(12.dp),
        color = colors.surface,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp)) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable { expanded = !expanded },
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    modifier = Modifier.weight(1f),
                ) {
                    Icon(
                        imageVector = toolIconForKind(item.kind),
                        contentDescription = null,
                        tint = colors.accent,
                        modifier = Modifier.size(16.dp),
                    )
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            text = item.title,
                            style = AgyTypography.label,
                            color = colors.textPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (item.argsPreview.isNotBlank() && !expanded) {
                            Text(
                                text = item.argsPreview,
                                style = AgyTypography.codeSmall,
                                color = colors.textMuted,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }

                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (durationText != null) {
                        Text(
                            text = durationText,
                            style = AgyTypography.codeSmall,
                            color = colors.textMuted,
                        )
                    }
                    Surface(
                        shape = RoundedCornerShape(999.dp),
                        color = statusColor.copy(alpha = 0.14f),
                    ) {
                        Text(
                            text = statusLabel,
                            style = AgyTypography.caption,
                            color = statusColor,
                            modifier = Modifier.padding(horizontal = 7.dp, vertical = 2.dp),
                        )
                    }
                    Icon(
                        imageVector = if (expanded) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore,
                        contentDescription = null,
                        tint = colors.textMuted,
                        modifier = Modifier.size(18.dp),
                    )
                }
            }

            if (item.inlineDiffs.isNotEmpty()) {
                Spacer(modifier = Modifier.height(8.dp))
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    item.inlineDiffs.forEach { diff ->
                        InlineMiniDiffCard(diff = diff, onViewFullDiff = { onViewFullDiff(diff) })
                    }
                }
            }

            AnimatedVisibility(visible = expanded) {
                Column(
                    modifier = Modifier.padding(top = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    if (item.argsPreview.isNotBlank()) {
                        Text(
                            text = "Parametreler",
                            style = AgyTypography.caption,
                            color = colors.textMuted,
                        )
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(8.dp))
                                .background(colors.background)
                                .border(1.dp, colors.border, RoundedCornerShape(8.dp))
                                .horizontalScroll(rememberScrollState())
                                .padding(10.dp),
                        ) {
                            Text(
                                text = item.argsPreview,
                                style = AgyTypography.codeSmall,
                                color = colors.textPrimary,
                            )
                        }
                    }
                    if (item.outputPreview.isNotBlank()) {
                        Text(
                            text = "Çıktı",
                            style = AgyTypography.caption,
                            color = colors.textMuted,
                        )
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(8.dp))
                                .background(colors.background)
                                .border(1.dp, colors.border, RoundedCornerShape(8.dp))
                                .horizontalScroll(rememberScrollState())
                                .padding(10.dp),
                        ) {
                            Text(
                                text = item.outputPreview.take(2000),
                                style = AgyTypography.codeSmall,
                                color = colors.textSecondary,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun InlineMiniDiffCard(
    diff: InlineDiffData,
    onViewFullDiff: () -> Unit,
) {
    val colors = AgyTheme.colors
    val removedLines = remember(diff) {
        if (diff.unifiedDiff.isNotBlank()) {
            diff.unifiedDiff.lines().filter { it.startsWith("-") && !it.startsWith("---") }
        } else {
            diff.oldText.lines().filter { it.isNotEmpty() }.map { "- $it" }
        }
    }
    val addedLines = remember(diff) {
        if (diff.unifiedDiff.isNotBlank()) {
            diff.unifiedDiff.lines().filter { it.startsWith("+") && !it.startsWith("+++") }
        } else {
            diff.newText.lines().filter { it.isNotEmpty() }.map { "+ $it" }
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(10.dp))
            .background(colors.background)
            .border(1.dp, colors.border, RoundedCornerShape(10.dp)),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.surfaceSecondary)
                .padding(horizontal = 10.dp, vertical = 6.dp),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                modifier = Modifier.weight(1f),
            ) {
                DiffGutterCanvas(
                    added = addedLines.size,
                    removed = removedLines.size,
                    modifier = Modifier.size(width = 34.dp, height = 7.dp),
                )
                Text(
                    text = diff.path,
                    style = AgyTypography.codeSmall,
                    color = colors.textPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            TextButton(onClick = onViewFullDiff) {
                Text(
                    text = "Tam Diff'i Gör",
                    style = AgyTypography.caption,
                    color = colors.accent,
                )
            }
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(vertical = 4.dp),
        ) {
            removedLines.take(4).forEach { line ->
                val display = if (line.startsWith("-")) line else "- $line"
                Text(
                    text = display,
                    style = AgyTypography.codeSmall,
                    color = colors.diffDelFg,
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(colors.diffDelBg)
                        .padding(horizontal = 10.dp, vertical = 2.dp),
                )
            }
            addedLines.take(4).forEach { line ->
                val display = if (line.startsWith("+")) line else "+ $line"
                Text(
                    text = display,
                    style = AgyTypography.codeSmall,
                    color = colors.diffAddFg,
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(colors.diffAddBg)
                        .padding(horizontal = 10.dp, vertical = 2.dp),
                )
            }
        }
    }
}

private fun toolIconForKind(kind: String): ImageVector {
    return when (kind.lowercase()) {
        "bash", "shell", "command", "exec" -> Icons.Rounded.Terminal
        "edit", "write", "patch" -> Icons.Rounded.Edit
        "read", "view" -> Icons.Rounded.Description
        "search", "grep", "find" -> Icons.Rounded.Search
        "mcp" -> Icons.Rounded.Extension
        else -> Icons.Rounded.Build
    }
}

@Composable
fun TimelineNoticeBanner(item: TimelineItem.Notice) {
    val colors = AgyTheme.colors
    val (icon, tint, bg) = when (item.kind) {
        NoticeKind.SWAP -> Triple(Icons.Rounded.SwapHoriz, colors.approvalAmber, colors.approvalAmber.copy(alpha = 0.12f))
        NoticeKind.ERROR -> Triple(Icons.Rounded.ErrorOutline, colors.error, colors.diffDelBg)
        NoticeKind.INFO -> Triple(Icons.Rounded.Info, colors.accent, colors.surfaceSecondary)
    }

    Surface(
        shape = RoundedCornerShape(12.dp),
        color = bg,
        border = BorderStroke(1.dp, tint.copy(alpha = 0.4f)),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
            verticalAlignment = Alignment.Top,
        ) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = tint,
                modifier = Modifier.size(18.dp),
            )
            Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = item.title,
                    style = AgyTypography.label,
                    color = tint,
                )
                Text(
                    text = item.message,
                    style = AgyTypography.bodyMedium,
                    color = colors.textPrimary,
                )
            }
        }
    }
}

// -----------------------------------------------------------------------------
// Assistant Markdown Renderer (Headings, Bold/Italic, Lists, Tables, Code Blocks)
// -----------------------------------------------------------------------------

private sealed interface MdBlock {
    data class Heading(val level: Int, val text: String) : MdBlock
    data class Paragraph(val text: String) : MdBlock
    data class BulletItem(val marker: String, val text: String) : MdBlock
    data class Blockquote(val text: String) : MdBlock
    data class CodeBlock(val language: String, val code: String) : MdBlock
    data class Table(val headers: List<String>, val rows: List<List<String>>) : MdBlock
    data object Divider : MdBlock
}

@Composable
fun AssistantMarkdownBlock(item: TimelineItem.AssistantMarkdown) {
    val colors = AgyTheme.colors
    val blocks = remember(item.markdown) { parseMarkdownBlocks(item.markdown) }

    SelectionContainer {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(vertical = 4.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            blocks.forEach { block ->
                when (block) {
                    is MdBlock.Heading -> {
                        val style = when (block.level) {
                            1 -> AgyTypography.headline
                            2 -> AgyTypography.title
                            else -> AgyTypography.body.copy(fontWeight = FontWeight.SemiBold)
                        }
                        Text(
                            text = parseInlineMarkdown(block.text, colors),
                            style = style,
                            color = colors.textPrimary,
                            modifier = Modifier.padding(top = 4.dp),
                        )
                    }

                    is MdBlock.Paragraph -> {
                        Text(
                            text = parseInlineMarkdown(block.text, colors),
                            style = AgyTypography.body,
                            color = colors.textPrimary,
                        )
                    }

                    is MdBlock.BulletItem -> {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalAlignment = Alignment.Top,
                        ) {
                            Text(
                                text = block.marker,
                                style = AgyTypography.body,
                                fontWeight = FontWeight.SemiBold,
                                color = colors.accent,
                            )
                            Text(
                                text = parseInlineMarkdown(block.text, colors),
                                style = AgyTypography.body,
                                color = colors.textPrimary,
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }

                    is MdBlock.Blockquote -> {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .background(colors.surface, RoundedCornerShape(8.dp))
                                .padding(horizontal = 10.dp, vertical = 8.dp),
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Box(
                                modifier = Modifier
                                    .width(3.dp)
                                    .height(20.dp)
                                    .background(colors.accent, RoundedCornerShape(2.dp)),
                            )
                            Text(
                                text = parseInlineMarkdown(block.text, colors),
                                style = AgyTypography.bodyMedium,
                                color = colors.textSecondary,
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }

                    is MdBlock.CodeBlock -> {
                        FencedCodeBlockCard(language = block.language, code = block.code)
                    }

                    is MdBlock.Table -> {
                        MarkdownTableView(headers = block.headers, rows = block.rows)
                    }

                    MdBlock.Divider -> {
                        HorizontalDivider(color = colors.border, thickness = 1.dp)
                    }
                }
            }
        }
    }
}

@Composable
private fun FencedCodeBlockCard(
    language: String,
    code: String,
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

    val highlighted = remember(code, language, colors) {
        highlightCodeSyntax(code = code, colors = colors)
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(12.dp))
            .background(colors.surface)
            .border(1.dp, colors.border, RoundedCornerShape(12.dp)),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.surfaceSecondary)
                .padding(horizontal = 12.dp, vertical = 6.dp),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = language.ifBlank { "kod" },
                style = AgyTypography.codeSmall,
                color = colors.textSecondary,
            )
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .clickable {
                        clipboard.setText(AnnotatedString(code))
                        copied = true
                    }
                    .padding(horizontal = 6.dp, vertical = 3.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Icon(
                    imageVector = if (copied) Icons.Rounded.Check else Icons.Rounded.ContentCopy,
                    contentDescription = "Kopyala",
                    tint = if (copied) colors.success else colors.textSecondary,
                    modifier = Modifier.size(14.dp),
                )
                Text(
                    text = if (copied) "Kopyalandı" else "Kopyala",
                    style = AgyTypography.caption,
                    color = if (copied) colors.success else colors.textSecondary,
                )
            }
        }

        Box(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.background)
                .horizontalScroll(rememberScrollState())
                .padding(12.dp),
        ) {
            Text(
                text = highlighted,
                style = AgyTypography.code,
                color = colors.textPrimary,
            )
        }
    }
}

@Composable
private fun MarkdownTableView(
    headers: List<String>,
    rows: List<List<String>>,
) {
    val colors = AgyTheme.colors
    val colCount = maxOf(headers.size, rows.maxOfOrNull { it.size } ?: 0)
    if (colCount == 0) return

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(10.dp))
            .border(1.dp, colors.border, RoundedCornerShape(10.dp))
            .horizontalScroll(rememberScrollState()),
    ) {
        Row(
            modifier = Modifier
                .background(colors.surfaceSecondary)
                .padding(vertical = 8.dp, horizontal = 10.dp),
            horizontalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            for (c in 0 until colCount) {
                Text(
                    text = headers.getOrNull(c).orEmpty(),
                    style = AgyTypography.label,
                    fontWeight = FontWeight.SemiBold,
                    color = colors.textPrimary,
                    modifier = Modifier.widthIn(min = 96.dp),
                )
            }
        }
        rows.forEach { row ->
            HorizontalDivider(color = colors.border, thickness = 1.dp)
            Row(
                modifier = Modifier
                    .background(colors.surface)
                    .padding(vertical = 7.dp, horizontal = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                for (c in 0 until colCount) {
                    Text(
                        text = parseInlineMarkdown(row.getOrNull(c).orEmpty(), colors),
                        style = AgyTypography.bodyMedium,
                        color = colors.textSecondary,
                        modifier = Modifier.widthIn(min = 96.dp),
                    )
                }
            }
        }
    }
}

private fun parseMarkdownBlocks(raw: String): List<MdBlock> {
    val lines = raw.replace("\r\n", "\n").lines()
    val blocks = mutableListOf<MdBlock>()
    var i = 0
    val paragraphBuffer = mutableListOf<String>()

    fun flushParagraph() {
        if (paragraphBuffer.isNotEmpty()) {
            blocks += MdBlock.Paragraph(paragraphBuffer.joinToString("\n"))
            paragraphBuffer.clear()
        }
    }

    while (i < lines.size) {
        val line = lines[i]
        val trimmed = line.trim()

        if (trimmed.startsWith("```")) {
            flushParagraph()
            val lang = trimmed.removePrefix("```").trim()
            val codeLines = mutableListOf<String>()
            i++
            while (i < lines.size && !lines[i].trim().startsWith("```")) {
                codeLines += lines[i]
                i++
            }
            if (i < lines.size) i++
            blocks += MdBlock.CodeBlock(language = lang, code = codeLines.joinToString("\n"))
            continue
        }

        if (trimmed.isEmpty()) {
            flushParagraph()
            i++
            continue
        }

        if (trimmed == "---" || trimmed == "***") {
            flushParagraph()
            blocks += MdBlock.Divider
            i++
            continue
        }

        if (trimmed.startsWith("#")) {
            val level = trimmed.takeWhile { it == '#' }.length
            if (level in 1..6 && trimmed.length > level && trimmed[level] == ' ') {
                flushParagraph()
                blocks += MdBlock.Heading(level = level, text = trimmed.substring(level + 1).trim())
                i++
                continue
            }
        }

        if (trimmed.startsWith("|") && i + 1 < lines.size && isTableSeparator(lines[i + 1])) {
            flushParagraph()
            val headers = splitTableRow(trimmed)
            i += 2
            val tableRows = mutableListOf<List<String>>()
            while (i < lines.size && lines[i].trim().startsWith("|")) {
                tableRows += splitTableRow(lines[i].trim())
                i++
            }
            blocks += MdBlock.Table(headers = headers, rows = tableRows)
            continue
        }

        if (trimmed.startsWith("> ")) {
            flushParagraph()
            blocks += MdBlock.Blockquote(trimmed.removePrefix("> ").trim())
            i++
            continue
        }

        if (trimmed.startsWith("- ") || trimmed.startsWith("* ")) {
            flushParagraph()
            blocks += MdBlock.BulletItem(marker = "•", text = trimmed.drop(2).trim())
            i++
            continue
        }

        val numMatch = Regex("^(\\d+)\\.\\s+(.*)$").find(trimmed)
        if (numMatch != null) {
            flushParagraph()
            blocks += MdBlock.BulletItem(
                marker = "${numMatch.groupValues[1]}.",
                text = numMatch.groupValues[2],
            )
            i++
            continue
        }

        paragraphBuffer += line
        i++
    }

    flushParagraph()
    return blocks
}

private fun isTableSeparator(line: String): Boolean {
    val t = line.trim()
    return t.startsWith("|") && t.contains("-") && t.all { it == '|' || it == '-' || it == ':' || it == ' ' }
}

private fun splitTableRow(line: String): List<String> {
    return line.trim().trim('|').split('|').map { it.trim() }
}

private fun parseInlineMarkdown(text: String, colors: AgyColors): AnnotatedString {
    return buildAnnotatedString {
        var idx = 0
        while (idx < text.length) {
            when {
                text.startsWith("**", idx) -> {
                    val end = text.indexOf("**", idx + 2)
                    if (end > idx + 2) {
                        withStyle(SpanStyle(fontWeight = FontWeight.SemiBold)) {
                            append(text.substring(idx + 2, end))
                        }
                        idx = end + 2
                    } else {
                        append(text[idx])
                        idx++
                    }
                }
                text[idx] == '`' -> {
                    val end = text.indexOf('`', idx + 1)
                    if (end > idx + 1) {
                        withStyle(
                            SpanStyle(
                                fontFamily = JetBrainsMonoFamily,
                                fontSize = 13.sp,
                                background = colors.surfaceSecondary,
                                color = colors.accent,
                            )
                        ) {
                            append(" ${text.substring(idx + 1, end)} ")
                        }
                        idx = end + 1
                    } else {
                        append(text[idx])
                        idx++
                    }
                }
                text[idx] == '*' -> {
                    val end = text.indexOf('*', idx + 1)
                    if (end > idx + 1) {
                        withStyle(SpanStyle(fontStyle = FontStyle.Italic)) {
                            append(text.substring(idx + 1, end))
                        }
                        idx = end + 1
                    } else {
                        append(text[idx])
                        idx++
                    }
                }
                text[idx] == '[' -> {
                    val closeBracket = text.indexOf(']', idx + 1)
                    val openParen = if (closeBracket > 0 && closeBracket + 1 < text.length && text[closeBracket + 1] == '(') {
                        closeBracket + 1
                    } else {
                        -1
                    }
                    val closeParen = if (openParen > 0) text.indexOf(')', openParen + 1) else -1
                    if (closeBracket > idx + 1 && closeParen > openParen) {
                        val label = text.substring(idx + 1, closeBracket)
                        withStyle(
                            SpanStyle(
                                color = colors.accent,
                                textDecoration = TextDecoration.Underline,
                            )
                        ) {
                            append(label)
                        }
                        idx = closeParen + 1
                    } else {
                        append(text[idx])
                        idx++
                    }
                }
                else -> {
                    append(text[idx])
                    idx++
                }
            }
        }
    }
}

private val CODE_KEYWORDS = setOf(
    "fun", "val", "var", "class", "interface", "object", "data", "sealed", "enum",
    "if", "else", "when", "for", "while", "return", "import", "package", "suspend",
    "private", "public", "internal", "override", "func", "type", "struct", "defer",
    "go", "select", "case", "const", "let", "async", "await", "function", "def",
    "true", "false", "null", "nil", "try", "catch", "throw",
)

private fun highlightCodeSyntax(code: String, colors: AgyColors): AnnotatedString {
    val keywordColor = colors.accent
    val stringColor = colors.success
    val commentColor = colors.textMuted
    val numberColor = Color(0xFF93C5FD)

    return buildAnnotatedString {
        var i = 0
        while (i < code.length) {
            val ch = code[i]
            when {
                // Line comment // or #
                (ch == '/' && i + 1 < code.length && code[i + 1] == '/') ||
                    (ch == '#' && (i == 0 || code[i - 1] == '\n')) -> {
                    val end = code.indexOf('\n', i).let { if (it < 0) code.length else it }
                    withStyle(SpanStyle(color = commentColor, fontStyle = FontStyle.Italic)) {
                        append(code.substring(i, end))
                    }
                    i = end
                }
                // String literal
                ch == '"' || ch == '\'' -> {
                    val quote = ch
                    var j = i + 1
                    while (j < code.length && code[j] != quote && code[j] != '\n') {
                        if (code[j] == '\\' && j + 1 < code.length) j += 2 else j++
                    }
                    if (j < code.length && code[j] == quote) j++
                    withStyle(SpanStyle(color = stringColor)) {
                        append(code.substring(i, j))
                    }
                    i = j
                }
                // Identifier or keyword
                ch.isLetter() || ch == '_' -> {
                    var j = i + 1
                    while (j < code.length && (code[j].isLetterOrDigit() || code[j] == '_')) j++
                    val word = code.substring(i, j)
                    if (word in CODE_KEYWORDS) {
                        withStyle(SpanStyle(color = keywordColor, fontWeight = FontWeight.Medium)) {
                            append(word)
                        }
                    } else {
                        append(word)
                    }
                    i = j
                }
                // Number literal
                ch.isDigit() -> {
                    var j = i + 1
                    while (j < code.length && (code[j].isDigit() || code[j] == '.' || code[j] == '_')) j++
                    withStyle(SpanStyle(color = numberColor)) {
                        append(code.substring(i, j))
                    }
                    i = j
                }
                else -> {
                    append(ch)
                    i++
                }
            }
        }
    }
}
