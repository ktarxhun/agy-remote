package app.agyremote.android.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import app.agyremote.android.MainActivity
import app.agyremote.android.R

object NotificationHelper {
    const val CHANNEL_SERVICE = "agyremote_service"
    const val CHANNEL_EVENTS = "agyremote_events"
    const val FOREGROUND_NOTIFICATION_ID = 1001

    fun createChannels(context: Context) {
        val mgr = context.getSystemService(NotificationManager::class.java) ?: return
        val serviceChannel = NotificationChannel(
            CHANNEL_SERVICE,
            "Arka Plan Bağlantısı",
            NotificationManager.IMPORTANCE_LOW
        ).apply {
            description = "Şifreli uzak oturum bağlantısını canlı tutar"
            lockscreenVisibility = Notification.VISIBILITY_PRIVATE
        }
        val eventChannel = NotificationChannel(
            CHANNEL_EVENTS,
            "Oturum Bildirimleri",
            NotificationManager.IMPORTANCE_HIGH
        ).apply {
            description = "Onay istekleri ve ajan yanıt bildirimleri"
            lockscreenVisibility = Notification.VISIBILITY_PRIVATE
        }
        mgr.createNotificationChannel(serviceChannel)
        mgr.createNotificationChannel(eventChannel)
    }

    fun formatText(kind: String, detail: String? = null, isLocked: Boolean = false): Pair<String, String> =
        formatNotification(kind = kind, detail = detail, isLocked = isLocked)

    fun formatNotification(kind: String, detail: String? = null, isLocked: Boolean = false): Pair<String, String> {
        if (isLocked) {
            val redactedBody = when (kind) {
                "permission_request" -> "Onay bekleniyor"
                "question_request" -> "Yanıt bekleniyor"
                "turn_done", "agent_response" -> "Ajan yanıtladı"
                "turn_error" -> "Oturumda hata oluştu"
                "swap_notice", "swap_updated", "swap_retry_confirm" -> "Hesap değiştirildi"
                "desktop_finished", "desktop.update" -> "Masaüstü oturumu bitti"
                "service" -> "Şifreli bağlantı etkin"
                else -> "Yeni bildirim"
            }
            return "AgyRemote" to redactedBody
        }

        val cleanDetail = detail?.trim()?.takeIf { it.isNotEmpty() }
        return when (kind) {
            "permission_request" -> "Onay bekleniyor" to (cleanDetail ?: "Araç izni gerekiyor")
            "question_request" -> "Yanıt bekleniyor" to (cleanDetail ?: "Ajan sorunuzu bekliyor")
            "turn_done", "agent_response" -> "Ajan yanıtladı" to (cleanDetail ?: "Yanıt tamamlandı")
            "turn_error" -> "Oturum hatası" to (cleanDetail ?: "İşlem sırasında hata oluştu")
            "swap_notice", "swap_updated", "swap_retry_confirm" -> "Hesap değiştirildi" to (cleanDetail ?: "Aktif hesap güncellendi")
            "desktop_finished", "desktop.update" -> "Masaüstü oturumu bitti" to (cleanDetail ?: "Masaüstü yanıtı tamamlandı")
            "service" -> "AgyRemote" to "Şifreli bağlantı etkin"
            else -> "AgyRemote" to (cleanDetail ?: "Yeni bildirim")
        }
    }

    fun buildForegroundNotification(
        context: Context,
        isLocked: Boolean = true
    ): Notification {
        val (title, body) = formatNotification("service", detail = null, isLocked = isLocked)
        val publicNotification = buildRedactedPublicNotification(context, CHANNEL_SERVICE, "service")

        val openIntent = PendingIntent.getActivity(
            context,
            0,
            Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val disconnectIntent = PendingIntent.getService(
            context,
            1,
            Intent(context, AgyForegroundService::class.java).setAction(AgyForegroundService.ACTION_DISCONNECT),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        return NotificationCompat.Builder(context, CHANNEL_SERVICE)
            .setSmallIcon(R.drawable.ic_launcher)
            .setContentTitle(title)
            .setContentText(body)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setVisibility(NotificationCompat.VISIBILITY_PRIVATE)
            .setPublicVersion(publicNotification)
            .setContentIntent(openIntent)
            .addAction(0, "Bağlantıyı Kes", disconnectIntent)
            .build()
    }

    fun buildEventNotification(
        context: Context,
        eventKind: String,
        isLocked: Boolean,
        detail: String? = null
    ): Notification {
        val (title, body) = formatNotification(kind = eventKind, detail = detail, isLocked = isLocked)
        val publicNotification = buildRedactedPublicNotification(context, CHANNEL_EVENTS, eventKind)

        val openIntent = PendingIntent.getActivity(
            context,
            2,
            Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        return NotificationCompat.Builder(context, CHANNEL_EVENTS)
            .setSmallIcon(R.drawable.ic_launcher)
            .setContentTitle(title)
            .setContentText(body)
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setVisibility(NotificationCompat.VISIBILITY_PRIVATE)
            .setPublicVersion(publicNotification)
            .setContentIntent(openIntent)
            .build()
    }

    private fun buildRedactedPublicNotification(
        context: Context,
        channelId: String,
        kind: String
    ): Notification {
        val (pubTitle, pubBody) = formatNotification(kind = kind, detail = null, isLocked = true)
        return NotificationCompat.Builder(context, channelId)
            .setSmallIcon(R.drawable.ic_launcher)
            .setContentTitle(pubTitle)
            .setContentText(pubBody)
            .build()
    }
}
