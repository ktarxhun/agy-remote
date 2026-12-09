package app.agyremote.android.ui.settings

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.DeleteForever
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import app.agyremote.android.service.SessionController
import app.agyremote.android.service.UserPreferencesState
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import app.agyremote.android.ui.theme.ThemeMode
import java.security.MessageDigest

/**
 * Application Settings screen covering auto-lock timeout, background foreground service
 * and per-event notification toggles, theme mode, paired PC fingerprint, lock/disconnect,
 * and unpair with confirmation dialog.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun SettingsScreen(
    prefs: UserPreferencesState,
    pairedHost: String?,
    deviceId: String?,
    serverPublicKey: ByteArray?,
    onAutoLockMinutesChange: (Int) -> Unit,
    onForegroundServiceToggle: (Boolean) -> Unit,
    onNotifyTurnDoneToggle: (Boolean) -> Unit,
    onNotifyApprovalToggle: (Boolean) -> Unit,
    onNotifyAccountSwapToggle: (Boolean) -> Unit,
    onNotifyDesktopFinishedToggle: (Boolean) -> Unit,
    onThemeModeChange: (ThemeMode) -> Unit,
    onLockAndDisconnect: () -> Unit,
    onUnpairConfirmed: () -> Unit,
    onBack: () -> Unit,
) {
    val colors = AgyTheme.colors
    var showUnpairDialog by remember { mutableStateOf(false) }

    val fingerprint = remember(serverPublicKey) {
        formatServerKeyFingerprint(serverPublicKey)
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
                        Text("Ayarlar", style = AgyTypography.title, color = colors.textPrimary)
                    },
                )
                HorizontalDivider(color = colors.border, thickness = 1.dp)
            }
        },
    ) { innerPadding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .navigationBarsPadding(),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            item(key = "security") {
                SettingsSectionCard(title = "Güvenlik ve Otomatik Kilit") {
                    Text(
                        text = "Arka planda kilitlenme süresi",
                        style = AgyTypography.bodyMedium,
                        color = colors.textPrimary,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val timeouts = listOf(
                            SessionController.AUTO_LOCK_OFF to "Kapalı",
                            0 to "Hemen",
                            1 to "1 dk",
                            5 to "5 dk",
                            15 to "15 dk",
                        )
                        timeouts.forEach { (minutes, label) ->
                            val selected = prefs.autoLockMinutes == minutes
                            FilterChip(
                                selected = selected,
                                onClick = { onAutoLockMinutesChange(minutes) },
                                label = { Text(label, style = AgyTypography.label) },
                                colors = FilterChipDefaults.filterChipColors(
                                    selectedContainerColor = colors.accent.copy(alpha = 0.2f),
                                    selectedLabelColor = colors.accent,
                                    containerColor = colors.background,
                                    labelColor = colors.textSecondary,
                                ),
                                border = FilterChipDefaults.filterChipBorder(
                                    enabled = true,
                                    selected = selected,
                                    borderColor = colors.border,
                                    selectedBorderColor = colors.accent,
                                ),
                            )
                        }
                    }
                    Text(
                        text = "Kapalı seçiliyse oturum çerezi ile her girişte Passkey sorulmaz.",
                        style = AgyTypography.caption,
                        color = colors.textMuted,
                    )

                    HorizontalDivider(color = colors.border, thickness = 1.dp)

                    Button(
                        onClick = onLockAndDisconnect,
                        modifier = Modifier.fillMaxWidth(),
                        shape = RoundedCornerShape(10.dp),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = colors.surfaceSecondary,
                            contentColor = colors.textPrimary,
                        ),
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Lock,
                            contentDescription = null,
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(modifier = Modifier.width(8.dp))
                        Text("Kilitle ve Bağlantıyı Kes", style = AgyTypography.label)
                    }
                }
            }

            item(key = "notifications") {
                SettingsSectionCard(title = "Arka Plan ve Bildirimler") {
                    SettingsSwitchRow(
                        title = "Arka Plan Bağlantı Servisi",
                        subtitle = "Oturum açıkken bağlantıyı canlı tutar ve anlık bildirim gönderir",
                        checked = prefs.foregroundServiceEnabled,
                        onCheckedChange = onForegroundServiceToggle,
                    )
                    HorizontalDivider(color = colors.border, thickness = 1.dp)
                    SettingsSwitchRow(
                        title = "İş bittiğinde bildir",
                        subtitle = "Ajan yanıtı tamamlandığında veya hata oluştuğunda",
                        checked = prefs.notifyTurnDone,
                        enabled = prefs.foregroundServiceEnabled,
                        onCheckedChange = onNotifyTurnDoneToggle,
                    )
                    SettingsSwitchRow(
                        title = "Onay bekliyorken bildir",
                        subtitle = "Araç izni, soru veya kota geçiş onayı istendiğinde",
                        checked = prefs.notifyApproval,
                        enabled = prefs.foregroundServiceEnabled,
                        onCheckedChange = onNotifyApprovalToggle,
                    )
                    SettingsSwitchRow(
                        title = "Hesap değiştiğinde bildir",
                        subtitle = "agy-swap otomatik veya elle hesap değiştirdiğinde",
                        checked = prefs.notifyAccountSwap,
                        enabled = prefs.foregroundServiceEnabled,
                        onCheckedChange = onNotifyAccountSwapToggle,
                    )
                    SettingsSwitchRow(
                        title = "Masaüstü oturumu bittiğinde bildir",
                        subtitle = "Salt okunur masaüstü oturumu yanıtını bitirdiğinde",
                        checked = prefs.notifyDesktopFinished,
                        enabled = prefs.foregroundServiceEnabled,
                        onCheckedChange = onNotifyDesktopFinishedToggle,
                    )
                }
            }

            item(key = "theme") {
                SettingsSectionCard(title = "Görünüm") {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        val modes = listOf(
                            ThemeMode.DARK to "Koyu",
                            ThemeMode.LIGHT to "Açık",
                            ThemeMode.SYSTEM to "Sistem",
                        )
                        modes.forEach { (mode, label) ->
                            val selected = prefs.themeMode == mode
                            FilterChip(
                                selected = selected,
                                onClick = { onThemeModeChange(mode) },
                                label = { Text(label, style = AgyTypography.label) },
                                colors = FilterChipDefaults.filterChipColors(
                                    selectedContainerColor = colors.accent.copy(alpha = 0.2f),
                                    selectedLabelColor = colors.accent,
                                    containerColor = colors.background,
                                    labelColor = colors.textSecondary,
                                ),
                                border = FilterChipDefaults.filterChipBorder(
                                    enabled = true,
                                    selected = selected,
                                    borderColor = colors.border,
                                    selectedBorderColor = colors.accent,
                                ),
                            )
                        }
                    }
                }
            }

            item(key = "paired_pc") {
                SettingsSectionCard(title = "Eşleştirilmiş Bilgisayar") {
                    KeyValueLine("Sunucu Adresi", pairedHost?.ifBlank { null } ?: "Eşleştirilmedi")
                    KeyValueLine("Cihaz Kimliği", deviceId?.ifBlank { null } ?: "Yok")
                    KeyValueLine("Anahtar Parmak İzi", fingerprint)

                    HorizontalDivider(color = colors.border, thickness = 1.dp)

                    OutlinedButton(
                        onClick = { showUnpairDialog = true },
                        modifier = Modifier.fillMaxWidth(),
                        shape = RoundedCornerShape(10.dp),
                        border = BorderStroke(1.dp, colors.error.copy(alpha = 0.6f)),
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.DeleteForever,
                            contentDescription = null,
                            tint = colors.error,
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(modifier = Modifier.width(8.dp))
                        Text(
                            text = "Eşleştirmeyi Kaldır",
                            style = AgyTypography.label,
                            color = colors.error,
                        )
                    }
                }
            }
        }
    }

    if (showUnpairDialog) {
        AlertDialog(
            onDismissRequest = { showUnpairDialog = false },
            containerColor = colors.surface,
            titleContentColor = colors.textPrimary,
            textContentColor = colors.textSecondary,
            title = { Text("Eşleştirme Kaldırılsın mı?") },
            text = {
                Text(
                    "Bu işlem Android Keystore içindeki cihaz özel anahtarını ve sunucu kimliğini kalıcı olarak siler. Yeniden bağlanmak için bilgisayardan agy-remote-daemon pair komutuyla QR kod okutmanız gerekir."
                )
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        showUnpairDialog = false
                        onUnpairConfirmed()
                    },
                ) {
                    Text("Kaldır", color = colors.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { showUnpairDialog = false }) {
                    Text("İptal", color = colors.textSecondary)
                }
            },
        )
    }
}

@Composable
private fun SettingsSectionCard(
    title: String,
    content: @Composable () -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        shape = RoundedCornerShape(14.dp),
        color = colors.surface,
        border = BorderStroke(1.dp, colors.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = title,
                style = AgyTypography.label,
                fontWeight = FontWeight.SemiBold,
                color = colors.accent,
            )
            content()
        }
    }
}

@Composable
private fun SettingsSwitchRow(
    title: String,
    subtitle: String,
    checked: Boolean,
    enabled: Boolean = true,
    onCheckedChange: (Boolean) -> Unit,
) {
    val colors = AgyTheme.colors
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(
            modifier = Modifier
                .weight(1f)
                .padding(end = 12.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = title,
                style = AgyTypography.bodyMedium,
                color = if (enabled) colors.textPrimary else colors.textMuted,
            )
            Text(
                text = subtitle,
                style = AgyTypography.caption,
                color = colors.textMuted,
            )
        }
        Switch(
            checked = checked,
            enabled = enabled,
            onCheckedChange = onCheckedChange,
            colors = SwitchDefaults.colors(
                checkedThumbColor = colors.onAccent,
                checkedTrackColor = colors.accent,
                uncheckedThumbColor = colors.textMuted,
                uncheckedTrackColor = colors.surfaceSecondary,
            ),
        )
    }
}

@Composable
private fun KeyValueLine(label: String, value: String) {
    val colors = AgyTheme.colors
    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Text(
            text = label,
            style = AgyTypography.caption,
            color = colors.textMuted,
        )
        Text(
            text = value,
            style = AgyTypography.codeSmall,
            color = colors.textPrimary,
        )
    }
}

private fun formatServerKeyFingerprint(serverPublicKey: ByteArray?): String {
    if (serverPublicKey == null || serverPublicKey.isEmpty()) return "Bilinmiyor"
    val digest = MessageDigest.getInstance("SHA-256").digest(serverPublicKey)
    return digest.take(12).joinToString(":") { b -> "%02X".format(b) }
}
