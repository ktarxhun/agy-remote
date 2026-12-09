package app.agyremote.android.ui.chat

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.provider.OpenableColumns
import android.util.Base64
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.AlternateEmail
import androidx.compose.material.icons.rounded.AttachFile
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.PhotoCamera
import androidx.compose.material.icons.rounded.PhotoLibrary
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import app.agyremote.android.net.ConfigOptionChoice
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import coil.compose.AsyncImage
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream

/**
 * Thumb-zone floating composer pill modeled after Claude Code mobile:
 * model/effort/mode pickers, pending image/@file attachments, multiline
 * streaming-safe input (steering when running), attach (+) sheet, and slash command sheet.
 */
@Composable
fun FloatingComposer(
    uiState: ChatUiState,
    onTextChange: (String) -> Unit,
    onSendOrSteer: () -> Unit,
    onCancelTurn: () -> Unit,
    onAttachImage: (name: String, mimeType: String, dataBase64: String, previewUri: String?) -> Unit,
    onAttachFileRef: (path: String) -> Unit,
    onRemoveAttachment: (index: Int) -> Unit,
    onSearchWorkspaceFiles: (query: String) -> Unit,
    onSelectModel: (String) -> Unit,
    onSelectEffort: (String) -> Unit,
    onSelectMode: (String) -> Unit,
    onError: (String) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val colors = AgyTheme.colors
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var showAttachSheet by remember { mutableStateOf(false) }
    var showFileSearchSheet by remember { mutableStateOf(false) }
    var showSlashSheet by remember { mutableStateOf(false) }

    val hasDraft = uiState.composerText.isNotBlank() || uiState.pendingAttachments.isNotEmpty()

    val galleryLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.PickVisualMedia(),
    ) { uri ->
        if (uri != null) {
            scope.launch {
                when (val outcome = readAndEncodeImageUri(context, uri)) {
                    is ImageReadOutcome.Success -> {
                        onAttachImage(
                            outcome.image.name,
                            outcome.image.mimeType,
                            outcome.image.base64,
                            uri.toString(),
                        )
                    }
                    is ImageReadOutcome.Failure -> {
                        onError(outcome.message)
                    }
                }
            }
        }
    }

    val cameraLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.TakePicturePreview(),
    ) { bitmap ->
        if (bitmap != null) {
            scope.launch {
                val base64 = encodeBitmapJpegBase64(bitmap)
                if (base64 != null) {
                    onAttachImage(
                        "kamera_${System.currentTimeMillis()}.jpg",
                        "image/jpeg",
                        base64,
                        null,
                    )
                } else {
                    onError("Görsel boyutu 10 MB sınırını aşıyor.")
                }
            }
        }
    }

    val cameraPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (granted) {
            cameraLauncher.launch(null)
        } else {
            onError("Kamera izni verilmedi.")
        }
    }

    fun launchCamera() {
        val granted = ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.CAMERA,
        ) == PackageManager.PERMISSION_GRANTED
        if (granted) {
            cameraLauncher.launch(null)
        } else {
            cameraPermissionLauncher.launch(Manifest.permission.CAMERA)
        }
    }

    Box(
        modifier = modifier
            .fillMaxWidth()
            .navigationBarsPadding()
            .imePadding()
            .padding(horizontal = 12.dp, vertical = 10.dp),
    ) {
        Surface(
            shape = RoundedCornerShape(24.dp),
            color = colors.surface,
            border = BorderStroke(
                width = 1.dp,
                color = if (uiState.isStreaming) colors.accent.copy(alpha = 0.5f) else colors.border,
            ),
            shadowElevation = 8.dp,
            modifier = Modifier.fillMaxWidth(),
        ) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                // Pending image thumbnails & @dosya chips preview strip
                if (uiState.pendingAttachments.isNotEmpty()) {
                    PendingAttachmentsStrip(
                        attachments = uiState.pendingAttachments,
                        onRemove = onRemoveAttachment,
                    )
                }

                // Expanding multiline text input
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .heightIn(min = 38.dp, max = 140.dp)
                        .padding(horizontal = 4.dp, vertical = 2.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    if (uiState.composerText.isEmpty()) {
                        Text(
                            text = if (uiState.isStreaming) {
                                "Çalışırken yönlendirme mesajı yazın..."
                            } else {
                                "Agy'ye mesaj yazın, @dosya veya /komut ekleyin..."
                            },
                            style = AgyTypography.body,
                            color = colors.textMuted,
                        )
                    }
                    BasicTextField(
                        value = uiState.composerText,
                        onValueChange = onTextChange,
                        textStyle = AgyTypography.body.copy(color = colors.textPrimary),
                        cursorBrush = SolidColor(colors.accent),
                        keyboardOptions = KeyboardOptions(
                            capitalization = KeyboardCapitalization.Sentences,
                        ),
                        maxLines = 6,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }

                // Bottom control row: Attach (+), Slash (/), Config pickers, Stop/Send CTA
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(4.dp),
                        modifier = Modifier.weight(1f),
                    ) {
                        ComposerIconPill(
                            onClick = { showAttachSheet = true },
                            contentDescription = "Ekle",
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Add,
                                contentDescription = "Ekle",
                                tint = colors.textPrimary,
                                modifier = Modifier.size(18.dp),
                            )
                        }

                        ComposerIconPill(
                            onClick = { showSlashSheet = true },
                            contentDescription = "Slash Komutları",
                        ) {
                            Text(
                                text = "/",
                                style = AgyTypography.codeMedium,
                                fontWeight = FontWeight.Bold,
                                color = colors.textPrimary,
                            )
                        }

                        Row(
                            modifier = Modifier
                                .weight(1f)
                                .horizontalScroll(rememberScrollState()),
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            ConfigPickerChip(
                                fallbackLabel = "Model",
                                selectedValue = uiState.selectedModel,
                                options = uiState.modelOptions,
                                onSelect = onSelectModel,
                            )
                            ConfigPickerChip(
                                fallbackLabel = "Efor",
                                selectedValue = uiState.selectedEffort,
                                options = uiState.effortOptions,
                                onSelect = onSelectEffort,
                            )
                            ConfigPickerChip(
                                fallbackLabel = "Mod",
                                selectedValue = uiState.selectedMode,
                                options = uiState.modeOptions,
                                tint = when (uiState.selectedMode.lowercase()) {
                                    "plan" -> colors.accent
                                    "auto" -> colors.approvalAmber
                                    else -> null
                                },
                                onSelect = onSelectMode,
                            )
                        }
                    }

                    Spacer(modifier = Modifier.width(6.dp))

                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        if (uiState.isStreaming && hasDraft) {
                            Surface(
                                onClick = onCancelTurn,
                                shape = CircleShape,
                                color = colors.surfaceSecondary,
                                border = BorderStroke(1.dp, colors.border),
                                modifier = Modifier.size(36.dp),
                            ) {
                                Box(contentAlignment = Alignment.Center) {
                                    Icon(
                                        imageVector = Icons.Rounded.Stop,
                                        contentDescription = "Durdur",
                                        tint = colors.error,
                                        modifier = Modifier.size(18.dp),
                                    )
                                }
                            }
                        }

                        val showStopPrimary = uiState.isStreaming && !hasDraft
                        val buttonEnabled = showStopPrimary || hasDraft
                        val buttonBg = if (buttonEnabled) colors.accent else colors.surfaceSecondary
                        val buttonFg = if (buttonEnabled) colors.onAccent else colors.textMuted

                        Surface(
                            onClick = {
                                if (showStopPrimary) {
                                    onCancelTurn()
                                } else if (hasDraft) {
                                    onSendOrSteer()
                                }
                            },
                            enabled = buttonEnabled,
                            shape = CircleShape,
                            color = buttonBg,
                            modifier = Modifier.size(38.dp),
                        ) {
                            Box(contentAlignment = Alignment.Center) {
                                Icon(
                                    imageVector = if (showStopPrimary) {
                                        Icons.Rounded.Stop
                                    } else {
                                        Icons.AutoMirrored.Rounded.Send
                                    },
                                    contentDescription = if (showStopPrimary) {
                                        "Durdur"
                                    } else if (uiState.isStreaming) {
                                        "Yönlendir"
                                    } else {
                                        "Gönder"
                                    },
                                    tint = buttonFg,
                                    modifier = Modifier.size(18.dp),
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (showAttachSheet) {
        AttachOptionsSheet(
            onDismiss = { showAttachSheet = false },
            onPickGallery = {
                showAttachSheet = false
                galleryLauncher.launch(
                    PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                )
            },
            onCaptureCamera = {
                showAttachSheet = false
                launchCamera()
            },
            onOpenFileSearch = {
                showAttachSheet = false
                onSearchWorkspaceFiles("")
                showFileSearchSheet = true
            },
        )
    }

    if (showFileSearchSheet) {
        WorkspaceFileSearchSheet(
            results = uiState.workspaceFileResults,
            isLoading = uiState.isSearchingFiles,
            onQueryChange = onSearchWorkspaceFiles,
            onSelectFile = { path ->
                onAttachFileRef(path)
                showFileSearchSheet = false
            },
            onDismiss = { showFileSearchSheet = false },
        )
    }

    if (showSlashSheet) {
        SlashCommandsSheet(
            commands = uiState.slashCommands,
            onSelectCommand = { cmd ->
                val current = uiState.composerText.trimStart()
                val nextText = if (current.isEmpty()) {
                    "${cmd.name} "
                } else {
                    "${cmd.name} $current"
                }
                onTextChange(nextText)
                showSlashSheet = false
            },
            onDismiss = { showSlashSheet = false },
        )
    }
}

@Composable
private fun ComposerIconPill(
    onClick: () -> Unit,
    contentDescription: String,
    content: @Composable () -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        onClick = onClick,
        shape = CircleShape,
        color = colors.surfaceSecondary,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.size(32.dp),
    ) {
        Box(contentAlignment = Alignment.Center) {
            content()
        }
    }
}

@Composable
private fun ConfigPickerChip(
    fallbackLabel: String,
    selectedValue: String,
    options: List<ConfigOptionChoice>,
    tint: Color? = null,
    onSelect: (String) -> Unit,
) {
    val colors = AgyTheme.colors
    var expanded by remember { mutableStateOf(false) }

    val selectedLabel = options.firstOrNull { it.value == selectedValue }?.name?.ifBlank { selectedValue }
        ?: selectedValue.ifBlank { fallbackLabel }
    val fgColor = tint ?: colors.textSecondary

    Box {
        Surface(
            onClick = { expanded = true },
            shape = RoundedCornerShape(999.dp),
            color = colors.surfaceSecondary,
            border = BorderStroke(1.dp, tint?.copy(alpha = 0.45f) ?: colors.border),
        ) {
            Row(
                modifier = Modifier.padding(horizontal = 9.dp, vertical = 5.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                Text(
                    text = selectedLabel,
                    style = AgyTypography.caption,
                    fontWeight = FontWeight.Medium,
                    color = fgColor,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Icon(
                    imageVector = Icons.Rounded.ExpandMore,
                    contentDescription = null,
                    tint = fgColor,
                    modifier = Modifier.size(14.dp),
                )
            }
        }

        DropdownMenu(
            expanded = expanded,
            onDismissRequest = { expanded = false },
            containerColor = colors.surfaceSecondary,
        ) {
            options.forEach { option ->
                val isSelected = option.value == selectedValue
                DropdownMenuItem(
                    text = {
                        Column {
                            Text(
                                text = option.name.ifBlank { option.value },
                                style = AgyTypography.bodyMedium,
                                fontWeight = if (isSelected) FontWeight.SemiBold else FontWeight.Normal,
                                color = if (isSelected) colors.accent else colors.textPrimary,
                            )
                            if (option.description.isNotBlank()) {
                                Text(
                                    text = option.description,
                                    style = AgyTypography.caption,
                                    color = colors.textMuted,
                                )
                            }
                        }
                    },
                    onClick = {
                        expanded = false
                        onSelect(option.value)
                    },
                )
            }
        }
    }
}

@Composable
private fun PendingAttachmentsStrip(
    attachments: List<ComposerAttachment>,
    onRemove: (Int) -> Unit,
) {
    val colors = AgyTheme.colors
    LazyRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth(),
    ) {
        itemsIndexed(attachments) { index, attachment ->
            when (attachment) {
                is ComposerAttachment.Image -> {
                    Box(modifier = Modifier.size(58.dp)) {
                        val thumbModifier = Modifier
                            .size(54.dp)
                            .align(Alignment.BottomStart)
                            .clip(RoundedCornerShape(10.dp))
                            .border(1.dp, colors.border, RoundedCornerShape(10.dp))

                        if (!attachment.previewUri.isNullOrBlank()) {
                            AsyncImage(
                                model = attachment.previewUri,
                                contentDescription = attachment.name,
                                contentScale = ContentScale.Crop,
                                modifier = thumbModifier,
                            )
                        } else {
                            val bmp = remember(attachment.dataBase64) {
                                runCatching {
                                    val bytes = Base64.decode(attachment.dataBase64, Base64.DEFAULT)
                                    BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.asImageBitmap()
                                }.getOrNull()
                            }
                            if (bmp != null) {
                                Image(
                                    bitmap = bmp,
                                    contentDescription = attachment.name,
                                    contentScale = ContentScale.Crop,
                                    modifier = thumbModifier,
                                )
                            }
                        }

                        Surface(
                            onClick = { onRemove(index) },
                            shape = CircleShape,
                            color = colors.background,
                            border = BorderStroke(1.dp, colors.border),
                            modifier = Modifier
                                .size(20.dp)
                                .align(Alignment.TopEnd),
                        ) {
                            Box(contentAlignment = Alignment.Center) {
                                Icon(
                                    imageVector = Icons.Rounded.Close,
                                    contentDescription = "Kaldır",
                                    tint = colors.textPrimary,
                                    modifier = Modifier.size(12.dp),
                                )
                            }
                        }
                    }
                }

                is ComposerAttachment.FileRef -> {
                    Surface(
                        shape = RoundedCornerShape(10.dp),
                        color = colors.surfaceSecondary,
                        border = BorderStroke(1.dp, colors.border),
                    ) {
                        Row(
                            modifier = Modifier.padding(start = 8.dp, end = 4.dp, top = 5.dp, bottom = 5.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.AttachFile,
                                contentDescription = null,
                                tint = colors.accent,
                                modifier = Modifier.size(14.dp),
                            )
                            Text(
                                text = "@${attachment.name}",
                                style = AgyTypography.codeSmall,
                                color = colors.textPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            IconButton(
                                onClick = { onRemove(index) },
                                modifier = Modifier.size(20.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Close,
                                    contentDescription = "Kaldır",
                                    tint = colors.textMuted,
                                    modifier = Modifier.size(12.dp),
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AttachOptionsSheet(
    onDismiss: () -> Unit,
    onPickGallery: () -> Unit,
    onCaptureCamera: () -> Unit,
    onOpenFileSearch: () -> Unit,
) {
    val colors = AgyTheme.colors
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = colors.surface,
        contentColor = colors.textPrimary,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = 20.dp)
                .padding(bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = "Bağlam Ekle",
                style = AgyTypography.title,
                color = colors.textPrimary,
            )

            AttachActionTile(
                icon = Icons.Rounded.PhotoLibrary,
                title = "Galeriden Görsel Seç",
                subtitle = "Ekran görüntüsü veya fotoğraf ekle",
                onClick = onPickGallery,
            )
            AttachActionTile(
                icon = Icons.Rounded.PhotoCamera,
                title = "Kamerayla Çek",
                subtitle = "Yeni bir fotoğraf çekip ekle",
                onClick = onCaptureCamera,
            )
            AttachActionTile(
                icon = Icons.Rounded.AlternateEmail,
                title = "Çalışma Alanından Dosya (@dosya)",
                subtitle = "Aktif projedeki dosyaları ara ve etiketle",
                onClick = onOpenFileSearch,
            )
        }
    }
}

@Composable
private fun AttachActionTile(
    icon: ImageVector,
    title: String,
    subtitle: String,
    onClick: () -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(14.dp),
        color = colors.surfaceSecondary,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 12.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Box(
                modifier = Modifier
                    .size(38.dp)
                    .clip(RoundedCornerShape(10.dp))
                    .background(colors.accent.copy(alpha = 0.14f)),
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    imageVector = icon,
                    contentDescription = null,
                    tint = colors.accent,
                    modifier = Modifier.size(20.dp),
                )
            }
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = title,
                    style = AgyTypography.bodyMedium,
                    fontWeight = FontWeight.Medium,
                    color = colors.textPrimary,
                )
                Text(
                    text = subtitle,
                    style = AgyTypography.caption,
                    color = colors.textMuted,
                )
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun WorkspaceFileSearchSheet(
    results: List<String>,
    isLoading: Boolean,
    onQueryChange: (String) -> Unit,
    onSelectFile: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    val colors = AgyTheme.colors
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var query by remember { mutableStateOf("") }

    LaunchedEffect(query) {
        delay(180L)
        onQueryChange(query)
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = colors.surface,
        contentColor = colors.textPrimary,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = 20.dp)
                .padding(bottom = 20.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = "Dosya Referansı Ekle (@dosya)",
                style = AgyTypography.title,
                color = colors.textPrimary,
            )

            OutlinedTextField(
                value = query,
                onValueChange = { query = it },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
                placeholder = {
                    Text(
                        text = "Dosya adı veya yolu ara...",
                        style = AgyTypography.bodyMedium,
                        color = colors.textMuted,
                    )
                },
                leadingIcon = {
                    Icon(
                        imageVector = Icons.Rounded.Search,
                        contentDescription = null,
                        tint = colors.textMuted,
                    )
                },
                trailingIcon = {
                    if (isLoading) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(18.dp),
                            strokeWidth = 2.dp,
                            color = colors.accent,
                        )
                    }
                },
                shape = RoundedCornerShape(12.dp),
                colors = OutlinedTextFieldDefaults.colors(
                    focusedBorderColor = colors.accent,
                    unfocusedBorderColor = colors.border,
                    focusedContainerColor = colors.background,
                    unfocusedContainerColor = colors.background,
                    focusedTextColor = colors.textPrimary,
                    unfocusedTextColor = colors.textPrimary,
                ),
            )

            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 160.dp, max = 340.dp),
                contentPadding = PaddingValues(vertical = 4.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                if (results.isEmpty() && !isLoading) {
                    item(key = "empty_files") {
                        Text(
                            text = "Eşleşen dosya bulunamadı.",
                            style = AgyTypography.bodyMedium,
                            color = colors.textMuted,
                            modifier = Modifier.padding(vertical = 12.dp),
                        )
                    }
                } else {
                    val distinctResults = results.distinct()
                    items(distinctResults, key = { it }) { path ->
                        Surface(
                            onClick = { onSelectFile(path) },
                            shape = RoundedCornerShape(10.dp),
                            color = colors.surfaceSecondary,
                            border = BorderStroke(1.dp, colors.border),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Description,
                                    contentDescription = null,
                                    tint = colors.accent,
                                    modifier = Modifier.size(16.dp),
                                )
                                Text(
                                    text = path,
                                    style = AgyTypography.codeSmall,
                                    color = colors.textPrimary,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SlashCommandsSheet(
    commands: List<SlashCommandUi>,
    onSelectCommand: (SlashCommandUi) -> Unit,
    onDismiss: () -> Unit,
) {
    val colors = AgyTheme.colors
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var filter by remember { mutableStateOf("") }

    val filtered = remember(commands, filter) {
        val q = filter.trim().lowercase()
        if (q.isEmpty()) {
            commands
        } else {
            commands.filter {
                it.name.lowercase().contains(q) || it.description.lowercase().contains(q)
            }
        }
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = colors.surface,
        contentColor = colors.textPrimary,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = 20.dp)
                .padding(bottom = 20.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.Terminal,
                    contentDescription = null,
                    tint = colors.accent,
                    modifier = Modifier.size(20.dp),
                )
                Text(
                    text = "Slash Komutları",
                    style = AgyTypography.title,
                    color = colors.textPrimary,
                )
            }

            if (commands.size > 5) {
                OutlinedTextField(
                    value = filter,
                    onValueChange = { filter = it },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                    placeholder = { Text("Komut filtrele...", color = colors.textMuted) },
                    shape = RoundedCornerShape(12.dp),
                    colors = OutlinedTextFieldDefaults.colors(
                        focusedBorderColor = colors.accent,
                        unfocusedBorderColor = colors.border,
                        focusedContainerColor = colors.background,
                        unfocusedContainerColor = colors.background,
                        focusedTextColor = colors.textPrimary,
                        unfocusedTextColor = colors.textPrimary,
                    ),
                )
            }

            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 120.dp, max = 340.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (filtered.isEmpty()) {
                    item(key = "no_slash_cmds") {
                        Text(
                            text = if (commands.isEmpty()) {
                                "Bu oturum için henüz slash komutu bildirilmedi."
                            } else {
                                "Filtre ile eşleşen komut yok."
                            },
                            style = AgyTypography.bodyMedium,
                            color = colors.textMuted,
                            modifier = Modifier.padding(vertical = 12.dp),
                        )
                    }
                } else {
                    itemsIndexed(
                        items = filtered,
                        key = { idx, cmd -> "${cmd.name}_$idx" },
                    ) { _, cmd ->
                        Surface(
                            shape = RoundedCornerShape(12.dp),
                            color = colors.surfaceSecondary,
                            border = BorderStroke(1.dp, colors.border),
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { onSelectCommand(cmd) },
                        ) {
                            Column(
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                verticalArrangement = Arrangement.spacedBy(3.dp),
                            ) {
                                Row(
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    Text(
                                        text = cmd.name,
                                        style = AgyTypography.codeMedium,
                                        color = colors.accent,
                                    )
                                    if (cmd.inputHint.isNotBlank()) {
                                        Text(
                                            text = cmd.inputHint,
                                            style = AgyTypography.codeSmall,
                                            color = colors.textMuted,
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                    }
                                }
                                if (cmd.description.isNotBlank()) {
                                    Text(
                                        text = cmd.description,
                                        style = AgyTypography.bodyMedium,
                                        color = colors.textSecondary,
                                    )
                                }
                            }
                        }
                    }
                }
            }
            HorizontalDivider(color = Color.Transparent)
        }
    }
}

private const val MAX_IMAGE_ATTACHMENT_BYTES = 10 * 1024 * 1024
private const val MAX_RAW_IMAGE_READ_BYTES = 25 * 1024 * 1024

private data class EncodedImageResult(
    val name: String,
    val mimeType: String,
    val base64: String,
)

private sealed interface ImageReadOutcome {
    data class Success(val image: EncodedImageResult) : ImageReadOutcome
    data class Failure(val message: String) : ImageReadOutcome
}

private suspend fun readAndEncodeImageUri(context: Context, uri: Uri): ImageReadOutcome {
    return withContext(Dispatchers.IO) {
        runCatching {
            val resolver = context.contentResolver
            val mime = resolver.getType(uri) ?: "image/jpeg"
            val displayName = resolveDisplayName(context, uri) ?: "gorsel_${System.currentTimeMillis()}.jpg"
            val rawBytes = resolver.openInputStream(uri)?.use { stream ->
                readBoundedBytes(stream, MAX_RAW_IMAGE_READ_BYTES)
            }
            if (rawBytes == null) {
                return@withContext ImageReadOutcome.Failure(
                    "Görsel okunamadı veya dosya 25 MB ham okuma sınırını aşıyor."
                )
            }
            val finalBytes = compressIfNeeded(rawBytes)
                ?: return@withContext ImageReadOutcome.Failure("Görsel boyutu 10 MB sınırını aşıyor.")
            if (finalBytes.size > MAX_IMAGE_ATTACHMENT_BYTES) {
                return@withContext ImageReadOutcome.Failure("Görsel boyutu 10 MB sınırını aşıyor.")
            }
            val finalMime = if (finalBytes !== rawBytes) "image/jpeg" else mime
            val b64 = Base64.encodeToString(finalBytes, Base64.NO_WRAP)
            ImageReadOutcome.Success(
                EncodedImageResult(name = displayName, mimeType = finalMime, base64 = b64)
            )
        }.getOrElse {
            ImageReadOutcome.Failure("Seçilen görsel okunamadı.")
        }
    }
}

private fun readBoundedBytes(input: java.io.InputStream, maxBytes: Int): ByteArray? {
    val buffer = ByteArray(8192)
    val out = ByteArrayOutputStream()
    var total = 0
    while (true) {
        val read = input.read(buffer)
        if (read <= 0) break
        total += read
        if (total > maxBytes) {
            return null
        }
        out.write(buffer, 0, read)
    }
    return out.toByteArray()
}

private fun resolveDisplayName(context: Context, uri: Uri): String? {
    return runCatching {
        context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)
            ?.use { cursor ->
                if (cursor.moveToFirst()) {
                    val idx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    if (idx >= 0) cursor.getString(idx) else null
                } else {
                    null
                }
            }
    }.getOrNull()
}

private fun compressIfNeeded(rawBytes: ByteArray): ByteArray? {
    if (rawBytes.size <= 1_200_000) return rawBytes
    val bitmap = BitmapFactory.decodeByteArray(rawBytes, 0, rawBytes.size)
        ?: return if (rawBytes.size <= MAX_IMAGE_ATTACHMENT_BYTES) rawBytes else null
    val maxDim = 1600
    val scale = minOf(
        1f,
        maxDim.toFloat() / maxOf(bitmap.width, bitmap.height).coerceAtLeast(1).toFloat(),
    )
    val target = if (scale < 1f) {
        Bitmap.createScaledBitmap(
            bitmap,
            (bitmap.width * scale).toInt().coerceAtLeast(1),
            (bitmap.height * scale).toInt().coerceAtLeast(1),
            true,
        )
    } else {
        bitmap
    }
    val out = ByteArrayOutputStream()
    target.compress(Bitmap.CompressFormat.JPEG, 85, out)
    var compressed = out.toByteArray()
    if (compressed.size > MAX_IMAGE_ATTACHMENT_BYTES) {
        out.reset()
        target.compress(Bitmap.CompressFormat.JPEG, 65, out)
        compressed = out.toByteArray()
    }
    if (target !== bitmap) target.recycle()
    bitmap.recycle()
    return if (compressed.size <= MAX_IMAGE_ATTACHMENT_BYTES) compressed else null
}

private suspend fun encodeBitmapJpegBase64(bitmap: Bitmap): String? {
    return withContext(Dispatchers.Default) {
        val out = ByteArrayOutputStream()
        bitmap.compress(Bitmap.CompressFormat.JPEG, 88, out)
        if (out.size() > MAX_IMAGE_ATTACHMENT_BYTES) {
            out.reset()
            bitmap.compress(Bitmap.CompressFormat.JPEG, 65, out)
        }
        val bytes = out.toByteArray()
        if (bytes.size > MAX_IMAGE_ATTACHMENT_BYTES) null else Base64.encodeToString(bytes, Base64.NO_WRAP)
    }
}
