package app.agyremote.android.ui.session

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AccountTree
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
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
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.agyremote.android.net.ConfigOptionChoice
import app.agyremote.android.net.ProjectInfo
import app.agyremote.android.net.RpcMethod
import app.agyremote.android.net.WorkspaceProjectsResult
import app.agyremote.android.ui.chat.ChatRpcTransport
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlinx.coroutines.launch
import kotlinx.serialization.json.Json

/**
 * Bottom sheet for starting a new agy ACP session: loads projects from the configured workspace via
 * workspace.projects, filters by search query, previews git branch and dirty line counts,
 * and lets the user pick initial Model, Effort, and Mode before launching sessions.create.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun NewSessionSheet(
    transport: ChatRpcTransport,
    cachedProjects: List<ProjectInfo>,
    modelOptions: List<ConfigOptionChoice>,
    effortOptions: List<ConfigOptionChoice>,
    modeOptions: List<ConfigOptionChoice>,
    initialModel: String,
    initialEffort: String,
    initialMode: String,
    preselectedProjectPath: String? = null,
    onDismiss: () -> Unit,
    onStartSession: (projectPath: String, model: String, effort: String, mode: String) -> Unit,
) {
    val colors = AgyTheme.colors
    val scope = rememberCoroutineScope()
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val json = remember {
        Json {
            ignoreUnknownKeys = true
            encodeDefaults = true
        }
    }

    var projects by remember { mutableStateOf(cachedProjects) }
    var isLoading by remember { mutableStateOf(false) }
    var errorMessage by remember { mutableStateOf<String?>(null) }
    var searchQuery by remember { mutableStateOf("") }

    var selectedPath by remember {
        mutableStateOf(
            preselectedProjectPath?.takeIf { it.isNotBlank() }
                ?: cachedProjects.firstOrNull()?.path.orEmpty()
        )
    }
    var selectedModel by remember {
        mutableStateOf(initialModel.ifBlank { modelOptions.firstOrNull()?.value.orEmpty() })
    }
    var selectedEffort by remember {
        mutableStateOf(initialEffort.ifBlank { "medium" })
    }
    var selectedMode by remember {
        mutableStateOf(initialMode.ifBlank { "accept_edits" })
    }

    fun loadProjects() {
        scope.launch {
            isLoading = true
            errorMessage = null
            transport.rpc(RpcMethod.WORKSPACE_PROJECTS)
                .onSuccess { elem ->
                    val res = runCatching {
                        json.decodeFromJsonElement(WorkspaceProjectsResult.serializer(), elem)
                    }.getOrNull()
                    if (res != null) {
                        projects = res.projects
                        if (selectedPath.isBlank()) {
                            selectedPath = res.projects.firstOrNull()?.path.orEmpty()
                        }
                    }
                    isLoading = false
                }
                .onFailure { err ->
                    errorMessage = err.message ?: "Projeler yüklenemedi"
                    isLoading = false
                }
        }
    }

    LaunchedEffect(Unit) {
        loadProjects()
    }

    val filteredProjects = remember(projects, searchQuery) {
        val q = searchQuery.trim().lowercase()
        if (q.isEmpty()) {
            projects
        } else {
            projects.filter { p ->
                p.name.lowercase().contains(q) ||
                    p.path.lowercase().contains(q) ||
                    p.gitBranch.lowercase().contains(q)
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
                .navigationBarsPadding(),
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 18.dp, vertical = 4.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column {
                    Text(
                        text = "Yeni agy Oturumu",
                        style = AgyTypography.title,
                        color = colors.textPrimary,
                    )
                    Text(
                        text = "Proje klasörü ve başlangıç ayarlarını seçin",
                        style = AgyTypography.caption,
                        color = colors.textMuted,
                    )
                }
                IconButton(onClick = { loadProjects() }, enabled = !isLoading) {
                    if (isLoading) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(18.dp),
                            strokeWidth = 2.dp,
                            color = colors.accent,
                        )
                    } else {
                        Icon(
                            imageVector = Icons.Rounded.Refresh,
                            contentDescription = "Projeleri Yenile",
                            tint = colors.textSecondary,
                        )
                    }
                }
            }

            OutlinedTextField(
                value = searchQuery,
                onValueChange = { searchQuery = it },
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 18.dp, vertical = 8.dp),
                singleLine = true,
                placeholder = {
                    Text(
                        text = "Proje ara...",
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

            errorMessage?.let { msg ->
                Text(
                    text = msg,
                    style = AgyTypography.caption,
                    color = colors.error,
                    modifier = Modifier.padding(horizontal = 18.dp, vertical = 4.dp),
                )
            }

            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = 120.dp, max = 260.dp),
                contentPadding = PaddingValues(horizontal = 18.dp, vertical = 6.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (filteredProjects.isEmpty()) {
                    item(key = "empty_projects") {
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = 20.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = if (isLoading) "Projeler taranıyor..." else "Eşleşen proje bulunamadı.",
                                style = AgyTypography.bodyMedium,
                                color = colors.textMuted,
                            )
                        }
                    }
                } else {
                    items(filteredProjects, key = { it.path }) { proj ->
                        ProjectSelectionRow(
                            project = proj,
                            selected = proj.path == selectedPath,
                            onClick = { selectedPath = proj.path },
                        )
                    }
                }
            }

            HorizontalDivider(color = colors.border, thickness = 1.dp)

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 18.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (modelOptions.isNotEmpty()) {
                    OptionChipRow(
                        label = "Model",
                        options = modelOptions,
                        selectedValue = selectedModel,
                        onSelect = { selectedModel = it },
                    )
                }
                if (effortOptions.isNotEmpty()) {
                    OptionChipRow(
                        label = "Düşünme",
                        options = effortOptions,
                        selectedValue = selectedEffort,
                        onSelect = { selectedEffort = it },
                    )
                }
                if (modeOptions.isNotEmpty()) {
                    OptionChipRow(
                        label = "Mod",
                        options = modeOptions,
                        selectedValue = selectedMode,
                        onSelect = { selectedMode = it },
                    )
                }

                Spacer(modifier = Modifier.height(4.dp))

                Button(
                    onClick = {
                        if (selectedPath.isNotBlank()) {
                            onStartSession(selectedPath, selectedModel, selectedEffort, selectedMode)
                        }
                    },
                    enabled = selectedPath.isNotBlank(),
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(48.dp),
                    shape = RoundedCornerShape(12.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    ),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.PlayArrow,
                        contentDescription = null,
                        modifier = Modifier.size(18.dp),
                    )
                    Spacer(modifier = Modifier.width(6.dp))
                    Text("Oturumu Başlat", style = AgyTypography.title)
                }
            }
        }
    }
}

@Composable
private fun ProjectSelectionRow(
    project: ProjectInfo,
    selected: Boolean,
    onClick: () -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(12.dp),
        color = if (selected) colors.surfaceSecondary else colors.background,
        border = BorderStroke(if (selected) 1.5.dp else 1.dp, if (selected) colors.accent else colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = project.name,
                        style = AgyTypography.bodyMedium,
                        fontWeight = FontWeight.SemiBold,
                        color = colors.textPrimary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (project.gitBranch.isNotBlank()) {
                        Surface(
                            shape = RoundedCornerShape(6.dp),
                            color = colors.surface,
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 6.dp, vertical = 1.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(3.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.AccountTree,
                                    contentDescription = null,
                                    tint = colors.textSecondary,
                                    modifier = Modifier.size(11.dp),
                                )
                                Text(
                                    text = project.gitBranch,
                                    style = AgyTypography.codeSmall,
                                    color = colors.textSecondary,
                                )
                            }
                        }
                    }
                }
                Text(
                    text = project.path,
                    style = AgyTypography.codeSmall,
                    color = colors.textMuted,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }

            if (project.dirtyFiles > 0) {
                Column(horizontalAlignment = Alignment.End) {
                    Text(
                        text = "${project.dirtyFiles} dosya",
                        style = AgyTypography.caption,
                        color = colors.approvalAmber,
                    )
                    Text(
                        text = "+${project.addedLines} -${project.removedLines}",
                        style = AgyTypography.codeSmall,
                        color = colors.textSecondary,
                    )
                }
            }

            if (selected) {
                Icon(
                    imageVector = Icons.Rounded.CheckCircle,
                    contentDescription = "Seçili",
                    tint = colors.accent,
                    modifier = Modifier.size(20.dp),
                )
            }
        }
    }
}

@Composable
private fun OptionChipRow(
    label: String,
    options: List<ConfigOptionChoice>,
    selectedValue: String,
    onSelect: (String) -> Unit,
) {
    val colors = AgyTheme.colors
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(rememberScrollState()),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = "$label:",
            style = AgyTypography.caption,
            color = colors.textMuted,
            modifier = Modifier.width(56.dp),
        )
        options.forEach { opt ->
            val isSelected = opt.value == selectedValue
            FilterChip(
                selected = isSelected,
                onClick = { onSelect(opt.value) },
                label = {
                    Text(
                        text = opt.name.ifBlank { opt.value },
                        style = AgyTypography.caption,
                    )
                },
                colors = FilterChipDefaults.filterChipColors(
                    selectedContainerColor = colors.accent.copy(alpha = 0.2f),
                    selectedLabelColor = colors.accent,
                    containerColor = colors.background,
                    labelColor = colors.textSecondary,
                ),
                border = FilterChipDefaults.filterChipBorder(
                    enabled = true,
                    selected = isSelected,
                    borderColor = colors.border,
                    selectedBorderColor = colors.accent,
                ),
            )
        }
    }
}
