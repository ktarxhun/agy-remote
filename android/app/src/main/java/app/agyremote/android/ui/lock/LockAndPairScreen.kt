package app.agyremote.android.ui.lock

import android.app.Activity
import android.os.Build
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Fingerprint
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.QrCodeScanner
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Security
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import app.agyremote.android.R
import app.agyremote.android.auth.PairingClient
import app.agyremote.android.ui.skia.LockMeshBackground
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request

private enum class HealthCheckState {
    IDLE,
    CHECKING,
    REACHABLE,
    OFFLINE,
}

/**
 * Lock and pairing entry screen backed by the AGSL [LockMeshBackground] shader.
 * Handles initial QR + Passkey pairing when unpaired, and Passkey unlock when paired.
 */
@Composable
fun LockAndPairScreen(
    isPaired: Boolean,
    pairedHost: String?,
    pairingClient: PairingClient,
    isBusy: Boolean,
    errorMessage: String?,
    onPairedSuccess: () -> Unit,
    onUnlockClick: () -> Unit,
    onResetPairing: () -> Unit,
    onDismissError: () -> Unit,
    isAutoConnecting: Boolean = false,
    hasSavedCookie: Boolean = false,
    onRetryCookieClick: (() -> Unit)? = null,
    healthChecker: (suspend (String) -> Boolean)? = null,
) {
    val colors = AgyTheme.colors
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var showScanner by remember { mutableStateOf(false) }
    var showResetConfirm by remember { mutableStateOf(false) }
    var localBusy by remember { mutableStateOf(false) }
    var localError by remember { mutableStateOf<String?>(null) }
    var healthState by remember { mutableStateOf(HealthCheckState.IDLE) }
    var healthTick by remember { mutableIntStateOf(0) }

    val effectiveBusy = isBusy || localBusy || isAutoConnecting
    val effectiveError = localError ?: errorMessage

    LaunchedEffect(pairedHost, healthTick) {
        val targetHost = pairedHost?.trim().orEmpty()
        if (targetHost.isEmpty()) {
            healthState = HealthCheckState.IDLE
            return@LaunchedEffect
        }
        healthState = HealthCheckState.CHECKING
        val reachable = runCatching {
            healthChecker?.invoke(targetHost) ?: pingDaemonHealth(pairingClient.httpClient, targetHost)
        }.getOrDefault(false)
        healthState = if (reachable) HealthCheckState.REACHABLE else HealthCheckState.OFFLINE
    }

    Box(modifier = Modifier.fillMaxSize()) {
        LockMeshBackground(modifier = Modifier.fillMaxSize())

        Column(
            modifier = Modifier
                .fillMaxSize()
                .statusBarsPadding()
                .navigationBarsPadding()
                .padding(horizontal = 24.dp, vertical = 20.dp),
            verticalArrangement = Arrangement.SpaceBetween,
        ) {
            // Top PC reachability pill
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                PcStatusPill(
                    host = pairedHost,
                    healthState = healthState,
                    onRefresh = { healthTick++ },
                )
                Surface(
                    shape = RoundedCornerShape(999.dp),
                    color = colors.surface.copy(alpha = 0.85f),
                    border = BorderStroke(1.dp, colors.border),
                ) {
                    Row(
                        modifier = Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(5.dp),
                    ) {
                        Icon(
                            imageVector = Icons.Rounded.Security,
                            contentDescription = null,
                            tint = colors.accent,
                            modifier = Modifier.size(14.dp),
                        )
                        Text(
                            text = "E2EE",
                            style = AgyTypography.caption,
                            color = colors.textSecondary,
                        )
                    }
                }
            }

            // Center hero & status card
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(18.dp),
            ) {
                Box(
                    modifier = Modifier
                        .size(56.dp)
                        .clip(RoundedCornerShape(16.dp))
                        .background(colors.surface.copy(alpha = 0.9f))
                        .border(1.dp, colors.border, RoundedCornerShape(16.dp)),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        imageVector = if (isPaired) Icons.Rounded.Lock else Icons.Rounded.QrCodeScanner,
                        contentDescription = null,
                        tint = colors.accent,
                        modifier = Modifier.size(28.dp),
                    )
                }

                Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text(
                        text = "AgyRemote",
                        style = AgyTypography.headline,
                        color = colors.textPrimary,
                    )
                    Text(
                        text = when {
                            isPaired && isAutoConnecting -> "Kayıtlı oturumunuz ile güvenli bağlantı kuruluyor."
                            isPaired -> "Çalışma alanınız kilitli. Oturum anahtarını açmak için doğrulama yapın."
                            else -> "Bilgisayarınızdaki Antigravity oturumlarına uçtan uca şifreli erişim için cihazınızı eşleştirin."
                        },
                        style = AgyTypography.body,
                        color = colors.textSecondary,
                    )
                }

                Surface(
                    shape = RoundedCornerShape(16.dp),
                    color = colors.surface.copy(alpha = 0.92f),
                    border = BorderStroke(1.dp, colors.border),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    if (isPaired) {
                        Column(
                            modifier = Modifier.padding(16.dp),
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(
                                text = "Eşleştirilmiş Sunucu",
                                style = AgyTypography.label,
                                color = colors.textMuted,
                            )
                            Text(
                                text = pairedHost?.takeIf { it.isNotBlank() } ?: stringResource(R.string.default_remote_host),
                                style = AgyTypography.codeMedium,
                                color = colors.textPrimary,
                            )
                            Text(
                                text = "X25519 + AES-256-GCM aktif · Proton Pass Passkey korumalı",
                                style = AgyTypography.caption,
                                color = colors.textSecondary,
                            )
                        }
                    } else {
                        Column(
                            modifier = Modifier.padding(16.dp),
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(
                                text = "Kurulum Adımları",
                                style = AgyTypography.label,
                                color = colors.textPrimary,
                            )
                            StepLine("1.", "PC terminalinde agy-remote-daemon pair komutunu çalıştırın")
                            StepLine("2.", "QR kodu okutun veya bağlantı adresini yapıştırın")
                            StepLine("3.", "Proton Pass üzerinden cihaz Passkey kaydını onaylayın")
                        }
                    }
                }

                if (!effectiveError.isNullOrBlank()) {
                    Surface(
                        shape = RoundedCornerShape(12.dp),
                        color = colors.diffDelBg,
                        border = BorderStroke(1.dp, colors.error.copy(alpha = 0.5f)),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            modifier = Modifier.padding(12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Text(
                                text = effectiveError,
                                style = AgyTypography.bodyMedium,
                                color = colors.diffDelFg,
                                modifier = Modifier.weight(1f),
                            )
                            TextButton(
                                onClick = {
                                    localError = null
                                    onDismissError()
                                },
                            ) {
                                Text("Kapat", color = colors.diffDelFg)
                            }
                        }
                    }
                }
            }

            // Bottom thumb-zone actions
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                if (isPaired) {
                    if (isAutoConnecting) {
                        Surface(
                            shape = RoundedCornerShape(14.dp),
                            color = colors.surface.copy(alpha = 0.94f),
                            border = BorderStroke(1.dp, colors.accent.copy(alpha = 0.5f)),
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(54.dp),
                        ) {
                            Row(
                                modifier = Modifier
                                    .fillMaxSize()
                                    .padding(horizontal = 16.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.Center,
                            ) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(20.dp),
                                    strokeWidth = 2.dp,
                                    color = colors.accent,
                                )
                                Spacer(modifier = Modifier.width(12.dp))
                                Text(
                                    text = "Kayıtlı oturum ile bağlanılıyor...",
                                    style = AgyTypography.title,
                                    color = colors.textPrimary,
                                )
                            }
                        }
                    } else if (hasSavedCookie && onRetryCookieClick != null) {
                        Button(
                            onClick = {
                                localError = null
                                onRetryCookieClick()
                            },
                            enabled = !effectiveBusy,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(54.dp),
                            shape = RoundedCornerShape(14.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = colors.accent,
                                contentColor = colors.onAccent,
                            ),
                        ) {
                            if (effectiveBusy) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(20.dp),
                                    strokeWidth = 2.dp,
                                    color = colors.onAccent,
                                )
                                Spacer(modifier = Modifier.width(10.dp))
                                Text("Doğrulanıyor...", style = AgyTypography.title)
                            } else {
                                Icon(
                                    imageVector = Icons.Rounded.Refresh,
                                    contentDescription = null,
                                    modifier = Modifier.size(22.dp),
                                )
                                Spacer(modifier = Modifier.width(10.dp))
                                Text("Kayıtlı Oturumla Bağlan", style = AgyTypography.title)
                            }
                        }

                        OutlinedButton(
                            onClick = {
                                localError = null
                                onUnlockClick()
                            },
                            enabled = !effectiveBusy,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(50.dp),
                            shape = RoundedCornerShape(14.dp),
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Icon(
                                imageVector = Icons.Rounded.Fingerprint,
                                contentDescription = null,
                                tint = colors.textPrimary,
                                modifier = Modifier.size(20.dp),
                            )
                            Spacer(modifier = Modifier.width(8.dp))
                            Text(
                                text = "Passkey ile Kilidi Aç",
                                style = AgyTypography.title,
                                color = colors.textPrimary,
                            )
                        }
                    } else {
                        Button(
                            onClick = {
                                localError = null
                                onUnlockClick()
                            },
                            enabled = !effectiveBusy,
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(54.dp),
                            shape = RoundedCornerShape(14.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = colors.accent,
                                contentColor = colors.onAccent,
                            ),
                        ) {
                            if (effectiveBusy) {
                                CircularProgressIndicator(
                                    modifier = Modifier.size(20.dp),
                                    strokeWidth = 2.dp,
                                    color = colors.onAccent,
                                )
                                Spacer(modifier = Modifier.width(10.dp))
                                Text("Doğrulanıyor...", style = AgyTypography.title)
                            } else {
                                Icon(
                                    imageVector = Icons.Rounded.Fingerprint,
                                    contentDescription = null,
                                    modifier = Modifier.size(22.dp),
                                )
                                Spacer(modifier = Modifier.width(10.dp))
                                Text("Passkey ile Kilidi Aç", style = AgyTypography.title)
                            }
                        }
                    }

                    OutlinedButton(
                        onClick = { showResetConfirm = true },
                        enabled = !effectiveBusy,
                        modifier = Modifier.fillMaxWidth(),
                        shape = RoundedCornerShape(14.dp),
                        border = BorderStroke(1.dp, colors.border),
                    ) {
                        Text(
                            text = "Cihaz Eşleşmesini Sıfırla",
                            style = AgyTypography.label,
                            color = colors.textSecondary,
                        )
                    }
                } else {
                    Button(
                        onClick = {
                            localError = null
                            showScanner = true
                        },
                        enabled = !effectiveBusy,
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(54.dp),
                        shape = RoundedCornerShape(14.dp),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = colors.accent,
                            contentColor = colors.onAccent,
                        ),
                    ) {
                        if (effectiveBusy) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                                color = colors.onAccent,
                            )
                            Spacer(modifier = Modifier.width(10.dp))
                            Text("Eşleştiriliyor...", style = AgyTypography.title)
                        } else {
                            Icon(
                                imageVector = Icons.Rounded.QrCodeScanner,
                                contentDescription = null,
                                modifier = Modifier.size(22.dp),
                            )
                            Spacer(modifier = Modifier.width(10.dp))
                            Text("QR Kodu Tara ve Eşleştir", style = AgyTypography.title)
                        }
                    }
                }
            }
        }
    }

    if (showScanner) {
        QrScannerSheet(
            onDismiss = { showScanner = false },
            onQrCaptured = { raw ->
                showScanner = false
                val parsed = pairingClient.parseQr(raw)
                if (parsed.isFailure) {
                    localError = parsed.exceptionOrNull()?.message ?: "QR kodu geçersiz"
                    return@QrScannerSheet
                }
                val qrPayload = parsed.getOrThrow()
                val activity = context as? Activity ?: context
                val deviceName = "${Build.MANUFACTURER} ${Build.MODEL}".trim()
                scope.launch {
                    localBusy = true
                    localError = null
                    try {
                        val res = pairingClient.pair(activity, qrPayload, deviceName)
                        if (res.isSuccess) {
                            onPairedSuccess()
                        } else {
                            localError = res.exceptionOrNull()?.message ?: "Eşleştirme başarısız oldu"
                        }
                    } finally {
                        qrPayload.wipe()
                        localBusy = false
                    }
                }
            },
        )
    }

    if (showResetConfirm) {
        AlertDialog(
            onDismissRequest = { showResetConfirm = false },
            containerColor = colors.surface,
            titleContentColor = colors.textPrimary,
            textContentColor = colors.textSecondary,
            title = { Text("Eşleşme Sıfırlansın mı?") },
            text = {
                Text("Bu işlem cihazdaki şifreleme anahtarlarını siler. Yeniden bağlanmak için QR kodunu tekrar okutmanız gerekir.")
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        showResetConfirm = false
                        onResetPairing()
                    },
                ) {
                    Text("Sıfırla", color = colors.error)
                }
            },
            dismissButton = {
                TextButton(onClick = { showResetConfirm = false }) {
                    Text("İptal", color = colors.textSecondary)
                }
            },
        )
    }
}

@Composable
private fun PcStatusPill(
    host: String?,
    healthState: HealthCheckState,
    onRefresh: () -> Unit,
) {
    val colors = AgyTheme.colors
    val (dotColor, label) = when {
        host.isNullOrBlank() -> colors.textMuted to "Eşleştirilmedi"
        healthState == HealthCheckState.CHECKING -> colors.approvalAmber to "PC kontrol ediliyor"
        healthState == HealthCheckState.REACHABLE -> colors.success to "PC Çevrimiçi"
        healthState == HealthCheckState.OFFLINE -> colors.error to "PC Çevrimdışı"
        else -> colors.textMuted to "Hazır"
    }

    Surface(
        shape = RoundedCornerShape(999.dp),
        color = colors.surface.copy(alpha = 0.88f),
        border = BorderStroke(1.dp, colors.border),
    ) {
        Row(
            modifier = Modifier.padding(start = 12.dp, end = 6.dp, top = 4.dp, bottom = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Box(
                modifier = Modifier
                    .size(8.dp)
                    .clip(CircleShape)
                    .background(dotColor),
            )
            Text(
                text = label,
                style = AgyTypography.label,
                color = colors.textPrimary,
            )
            if (!host.isNullOrBlank()) {
                IconButton(
                    onClick = onRefresh,
                    modifier = Modifier.size(24.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Refresh,
                        contentDescription = "Durumu Yenile",
                        tint = colors.textSecondary,
                        modifier = Modifier.size(14.dp),
                    )
                }
            }
        }
    }
}

@Composable
private fun StepLine(num: String, text: String) {
    val colors = AgyTheme.colors
    Row(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.Top,
    ) {
        Text(
            text = num,
            style = AgyTypography.codeMedium,
            fontWeight = FontWeight.SemiBold,
            color = colors.accent,
        )
        Text(
            text = text,
            style = AgyTypography.bodyMedium,
            color = colors.textSecondary,
        )
    }
}

private suspend fun pingDaemonHealth(client: OkHttpClient, host: String): Boolean = withContext(Dispatchers.IO) {
    val trimmed = host.trim().trimEnd('/')
    if (trimmed.isEmpty()) return@withContext false
    val base = if (trimmed.startsWith("http://") || trimmed.startsWith("https://")) {
        trimmed
    } else {
        "https://$trimmed"
    }
    val req = Request.Builder().url("$base/health").get().build()
    runCatching {
        client.newCall(req).execute().use { resp -> resp.isSuccessful }
    }.getOrDefault(false)
}
