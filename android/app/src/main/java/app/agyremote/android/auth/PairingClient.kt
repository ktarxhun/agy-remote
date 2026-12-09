package app.agyremote.android.auth

import android.content.Context
import app.agyremote.android.crypto.E2eeEngine
import app.agyremote.android.crypto.FrameCipher
import app.agyremote.android.crypto.IdentityVault
import app.agyremote.android.crypto.SessionKeys
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.Call
import okhttp3.Callback
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import java.net.URI
import java.net.URLDecoder
import java.nio.charset.StandardCharsets
import java.time.Instant
import java.util.Base64
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

class HandshakeVerificationException(message: String) : SecurityException(message)

class CookieMissingException(message: String) : IllegalStateException(message)

class CookieRejectedException(message: String) : IllegalStateException(message)

class HttpStatusException(val code: Int, val responseBody: String) :
    IOException("HTTP $code: $responseBody")

data class PairingQrPayload(
    val v: Int,
    val host: String,
    val serverPub: ByteArray,
    val pairToken: ByteArray
) {
    fun wipe() {
        pairToken.fill(0)
    }

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is PairingQrPayload) return false
        return v == other.v &&
            host == other.host &&
            serverPub.contentEquals(other.serverPub) &&
            pairToken.contentEquals(other.pairToken)
    }

    override fun hashCode(): Int {
        var result = v
        result = 31 * result + host.hashCode()
        result = 31 * result + serverPub.contentHashCode()
        result = 31 * result + pairToken.contentHashCode()
        return result
    }
}

data class ActiveClientSession(
    val host: String,
    val deviceId: String,
    val sid: String,
    val resumeToken: String,
    val expiresAt: Instant,
    val rootKeys: SessionKeys,
    val wsCipher: FrameCipher,
    val resumeSeq: Long = 0L
) {
    fun isExpired(now: Instant = Instant.now()): Boolean = !now.isBefore(expiresAt)

    fun wipe() {
        wsCipher.wipe()
        rootKeys.wipe()
    }
}

class PairingClient(
    private val http: OkHttpClient,
    private val vault: IdentityVault,
    private val passkeyManager: PasskeyAuthenticator,
    private val baseUrlBuilder: (String) -> String = { host ->
        val trimmed = host.trim().trimEnd('/')
        if (trimmed.startsWith("http://") || trimmed.startsWith("https://")) {
            trimmed
        } else {
            "https://$trimmed"
        }
    }
) {
    val httpClient: OkHttpClient
        get() = http

    private val json = Json { ignoreUnknownKeys = true }
    private val b64Enc = Base64.getUrlEncoder().withoutPadding()
    private val b64Dec = Base64.getUrlDecoder()
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()

    @Serializable
    private data class QrJsonModel(
        val v: Int,
        val host: String,
        val server_pub: String,
        val pair_token: String
    )

    @Serializable
    private data class EnvelopeDto(val envelope: String)

    @Serializable
    private data class FrameDto(val frame: String)

    @Serializable
    private data class PairBeginResponseDto(
        val pair_session_id: String,
        val device_id: String,
        val webauthn_options: JsonElement
    )

    @Serializable
    private data class PairFinishResponseDto(
        val device_id: String,
        val paired_at: String
    )

    @Serializable
    private data class AuthBeginResponseDto(
        val handshake_id: String,
        val s_eph: String,
        val webauthn_options: JsonElement,
        val handshake_tag: String
    )

    @Serializable
    private data class CookieBeginResponseDto(
        val handshake_id: String,
        val s_eph: String,
        val challenge: String,
        val handshake_tag: String
    )

    @Serializable
    private data class AuthFinishPlainDto(
        val sid: String,
        val resume_token: String,
        val expires_at: String,
        val session_cookie: String? = null,
        val cookie_expires_at: String? = null
    )

    @Serializable
    private data class AuthResumePlainDto(
        val sid: String,
        val expires_at: String
    )

    fun hasSavedSessionCookie(): Boolean {
        if (vault.loadPairedIdentity() == null) return false
        val cookie = vault.loadSessionCookie() ?: return false
        cookie.fill(0)
        return true
    }

    fun clearSavedSessionCookie() {
        vault.clearSessionCookie()
    }

    fun parseQr(raw: String): Result<PairingQrPayload> = runCatching {
        val trimmed = raw.trim()
        require(trimmed.isNotEmpty()) { "QR içeriği boş" }

        if (trimmed.startsWith("{")) {
            val dto = json.decodeFromString(QrJsonModel.serializer(), trimmed)
            buildValidatedQrPayload(dto.v, dto.host, dto.server_pub, dto.pair_token)
        } else if (trimmed.startsWith("agyremote://", ignoreCase = true)) {
            val uri = URI(trimmed)
            require(uri.scheme.equals("agyremote", ignoreCase = true)) { "Geçersiz QR şeması" }
            require(uri.host.equals("pair", ignoreCase = true)) { "Geçersiz QR hedefi" }
            val params = parseQueryParams(uri.rawQuery ?: "")
            val v = params["v"]?.toIntOrNull() ?: throw IllegalArgumentException("Eksik v parametresi")
            val host = params["host"] ?: throw IllegalArgumentException("Eksik host parametresi")
            val serverPubB64 = params["server_pub"] ?: throw IllegalArgumentException("Eksik server_pub")
            val pairTokenB64 = params["pair_token"] ?: throw IllegalArgumentException("Eksik pair_token")
            buildValidatedQrPayload(v, host, serverPubB64, pairTokenB64)
        } else {
            throw IllegalArgumentException("Tanınmayan QR biçimi")
        }
    }

    private fun buildValidatedQrPayload(
        v: Int,
        host: String,
        serverPubB64: String,
        pairTokenB64: String
    ): PairingQrPayload {
        require(v == 1) { "Desteklenmeyen protokol sürümü: $v" }
        val cleanHost = host.trim()
        require(cleanHost.isNotEmpty()) { "Sunucu adresi boş olamaz" }
        val serverPub = decodeBase64Url(serverPubB64)
        require(serverPub.size == E2eeEngine.KEY_SIZE) { "Geçersiz server_pub uzunluğu" }
        val pairToken = decodeBase64Url(pairTokenB64)
        require(pairToken.isNotEmpty()) { "pair_token boş olamaz" }
        return PairingQrPayload(v = v, host = cleanHost, serverPub = serverPub, pairToken = pairToken)
    }

    suspend fun pair(activity: Context, qr: PairingQrPayload, deviceName: String): Result<Unit> {
        val cStaticKP = E2eeEngine.generateKeyPair()
        return try {
            val resolvedName = deviceName.trim().ifEmpty { "Android İstemci" }
            val devicePubB64 = b64Enc.encodeToString(cStaticKP.publicKey)
            val baseUrl = baseUrlBuilder(qr.host)

            val beginPlain = buildJsonObject {
                put("device_name", resolvedName)
                put("device_pub", devicePubB64)
            }.toString().encodeToByteArray()

            val beginEnvelope = E2eeEngine.sealPairing(qr.serverPub, qr.pairToken, beginPlain)
            val beginReqBody = json.encodeToString(
                EnvelopeDto.serializer(),
                EnvelopeDto(b64Enc.encodeToString(beginEnvelope))
            )
            val beginRespRaw = postJson("$baseUrl/api/v1/pair/begin", beginReqBody)
            val beginRespEnv = json.decodeFromString(EnvelopeDto.serializer(), beginRespRaw)
            val beginPlainResp = E2eeEngine.openPairing(
                recipientPriv = cStaticKP.privateKey,
                pairToken = qr.pairToken,
                envelope = decodeBase64Url(beginRespEnv.envelope)
            ).decodeToString()
            val beginDto = json.decodeFromString(PairBeginResponseDto.serializer(), beginPlainResp)

            val attestationJson = passkeyManager.createPasskey(activity, beginDto.webauthn_options.toString())
            val attestationElem = json.parseToJsonElement(attestationJson)

            val finishPlain = buildJsonObject {
                put("pair_session_id", beginDto.pair_session_id)
                put("device_name", resolvedName)
                put("device_pub", devicePubB64)
                put("attestation", attestationElem)
            }.toString().encodeToByteArray()

            val finishEnvelope = E2eeEngine.sealPairing(qr.serverPub, qr.pairToken, finishPlain)
            val finishReqBody = json.encodeToString(
                EnvelopeDto.serializer(),
                EnvelopeDto(b64Enc.encodeToString(finishEnvelope))
            )
            val finishRespRaw = postJson("$baseUrl/api/v1/pair/finish", finishReqBody)
            val finishRespEnv = json.decodeFromString(EnvelopeDto.serializer(), finishRespRaw)
            val finishPlainResp = E2eeEngine.openPairing(
                recipientPriv = cStaticKP.privateKey,
                pairToken = qr.pairToken,
                envelope = decodeBase64Url(finishRespEnv.envelope)
            ).decodeToString()
            val finishDto = json.decodeFromString(PairFinishResponseDto.serializer(), finishPlainResp)
            require(finishDto.device_id == beginDto.device_id) { "Sunucu device_id uyuşmazlığı" }

            vault.storePairingIdentity(
                cStaticPriv = cStaticKP.privateKey,
                serverPub = qr.serverPub,
                deviceId = finishDto.device_id,
                host = qr.host
            )
            Result.success(Unit)
        } catch (ce: CancellationException) {
            throw ce
        } catch (t: Throwable) {
            Result.failure(t)
        } finally {
            cStaticKP.wipe()
        }
    }

    suspend fun login(activity: Context): Result<ActiveClientSession> {
        val identity = vault.loadPairedIdentity()
            ?: return Result.failure(IllegalStateException("Eşleştirilmiş cihaz bulunamadı"))
        val cStaticPriv = vault.loadClientStaticPrivateKey()
            ?: return Result.failure(IllegalStateException("Cihaz özel anahtarı bulunamadı"))

        val cEphKP = E2eeEngine.generateKeyPair()
        var sessionKeys: SessionKeys? = null
        var hsCipher: FrameCipher? = null

        return try {
            val baseUrl = baseUrlBuilder(identity.host)
            val beginBody = buildJsonObject {
                put("device_id", identity.deviceId)
                put("c_eph", b64Enc.encodeToString(cEphKP.publicKey))
            }.toString()

            val beginRaw = postJson("$baseUrl/api/v1/auth/begin", beginBody)
            val beginResp = json.decodeFromString(AuthBeginResponseDto.serializer(), beginRaw)

            val sEphPub = decodeBase64Url(beginResp.s_eph)
            require(sEphPub.size == E2eeEngine.KEY_SIZE) { "Geçersiz s_eph uzunluğu" }
            val tag = decodeBase64Url(beginResp.handshake_tag)
            val optionsObj = beginResp.webauthn_options.jsonObject
            val challengeB64 = optionsObj["challenge"]?.jsonPrimitive?.content
                ?: throw IllegalArgumentException("webauthn_options içinde challenge eksik")
            val challenge = decodeBase64Url(challengeB64)

            val derived = deriveAndVerifyHandshakeKeys(
                cStaticPriv = cStaticPriv,
                cEphKP = cEphKP,
                sStaticPub = identity.serverPub,
                sEphPub = sEphPub,
                deviceId = identity.deviceId,
                challenge = challenge,
                tag = tag
            )
            sessionKeys = derived

            // Long-lived static & ephemeral privates are no longer needed once keys are derived.
            cStaticPriv.fill(0)
            cEphKP.wipe()

            val assertionJson = passkeyManager.getPasskey(activity, beginResp.webauthn_options.toString())

            val handshakeCipher = FrameCipher(
                sid = beginResp.handshake_id,
                sendKey = derived.clientToServer,
                recvKey = derived.serverToClient
            )
            hsCipher = handshakeCipher

            val encryptedAssertion = handshakeCipher.encryptWithSeq(0L, assertionJson.encodeToByteArray())
            val finishBody = buildJsonObject {
                put("handshake_id", beginResp.handshake_id)
                put("frame", b64Enc.encodeToString(encryptedAssertion))
            }.toString()

            val finishRaw = postJson("$baseUrl/api/v1/auth/finish", finishBody)
            val finishDto = json.decodeFromString(FrameDto.serializer(), finishRaw)
            val plainSession = handshakeCipher.decryptWithSeq(0L, decodeBase64Url(finishDto.frame)).decodeToString()
            handshakeCipher.wipe()
            hsCipher = null

            val sessionDto = json.decodeFromString(AuthFinishPlainDto.serializer(), plainSession)
            persistOptionalSessionCookie(sessionDto.session_cookie)
            val active = buildActiveSession(identity.host, identity.deviceId, sessionDto, derived)
            sessionKeys = null
            Result.success(active)
        } catch (ce: CancellationException) {
            sessionKeys?.wipe()
            hsCipher?.wipe()
            throw ce
        } catch (t: Throwable) {
            sessionKeys?.wipe()
            hsCipher?.wipe()
            Result.failure(t)
        } finally {
            cStaticPriv.fill(0)
            cEphKP.wipe()
        }
    }

    /**
     * Authenticates using a persisted encrypted session cookie over a fresh 3-DH handshake
     * without prompting the user for Passkey verification.
     */
    suspend fun loginWithCookie(): Result<ActiveClientSession> {
        val identity = vault.loadPairedIdentity()
            ?: return Result.failure(CookieMissingException("Eşleştirilmiş cihaz bulunamadı"))
        val cookieBytes = vault.loadSessionCookie()
            ?: return Result.failure(CookieMissingException("Kayıtlı oturum çerezi bulunamadı"))
        val cStaticPriv = vault.loadClientStaticPrivateKey()
        if (cStaticPriv == null) {
            cookieBytes.fill(0)
            return Result.failure(IllegalStateException("Cihaz özel anahtarı bulunamadı"))
        }

        val cEphKP = E2eeEngine.generateKeyPair()
        var sessionKeys: SessionKeys? = null
        var hsCipher: FrameCipher? = null

        return try {
            val baseUrl = baseUrlBuilder(identity.host)
            val beginBody = buildJsonObject {
                put("device_id", identity.deviceId)
                put("c_eph", b64Enc.encodeToString(cEphKP.publicKey))
            }.toString()

            val beginRaw = postJson("$baseUrl/api/v1/auth/cookie/begin", beginBody)
            val beginResp = json.decodeFromString(CookieBeginResponseDto.serializer(), beginRaw)

            val sEphPub = decodeBase64Url(beginResp.s_eph)
            require(sEphPub.size == E2eeEngine.KEY_SIZE) { "Geçersiz s_eph uzunluğu" }
            val tag = decodeBase64Url(beginResp.handshake_tag)
            val challenge = decodeBase64Url(beginResp.challenge)

            val derived = deriveAndVerifyHandshakeKeys(
                cStaticPriv = cStaticPriv,
                cEphKP = cEphKP,
                sStaticPub = identity.serverPub,
                sEphPub = sEphPub,
                deviceId = identity.deviceId,
                challenge = challenge,
                tag = tag
            )
            sessionKeys = derived

            cStaticPriv.fill(0)
            cEphKP.wipe()

            val handshakeCipher = FrameCipher(
                sid = beginResp.handshake_id,
                sendKey = derived.clientToServer,
                recvKey = derived.serverToClient,
                sendDir = FrameCipher.DIR_C2S,
                recvDir = FrameCipher.DIR_S2C
            )
            hsCipher = handshakeCipher

            val cookiePayload = buildJsonObject {
                put("session_cookie", b64Enc.encodeToString(cookieBytes))
            }.toString().encodeToByteArray()
            val reqFrame = try {
                handshakeCipher.encryptWithSeq(0L, cookiePayload)
            } finally {
                cookiePayload.fill(0)
            }

            val finishBody = buildJsonObject {
                put("handshake_id", beginResp.handshake_id)
                put("frame", b64Enc.encodeToString(reqFrame))
            }.toString()

            val finishRaw = postJson("$baseUrl/api/v1/auth/cookie/finish", finishBody)
            val finishDto = json.decodeFromString(FrameDto.serializer(), finishRaw)
            val plainSession = handshakeCipher.decryptWithSeq(0L, decodeBase64Url(finishDto.frame)).decodeToString()
            handshakeCipher.wipe()
            hsCipher = null

            val sessionDto = json.decodeFromString(AuthFinishPlainDto.serializer(), plainSession)
            persistOptionalSessionCookie(sessionDto.session_cookie)
            val active = buildActiveSession(identity.host, identity.deviceId, sessionDto, derived)
            sessionKeys = null
            Result.success(active)
        } catch (ce: CancellationException) {
            sessionKeys?.wipe()
            hsCipher?.wipe()
            throw ce
        } catch (httpErr: HttpStatusException) {
            sessionKeys?.wipe()
            hsCipher?.wipe()
            if (httpErr.code == 401) {
                vault.clearSessionCookie()
                Result.failure(CookieRejectedException("Oturum çerezi geçersiz veya süresi dolmuş"))
            } else {
                Result.failure(httpErr)
            }
        } catch (t: Throwable) {
            sessionKeys?.wipe()
            hsCipher?.wipe()
            Result.failure(t)
        } finally {
            cookieBytes.fill(0)
            cStaticPriv.fill(0)
            cEphKP.wipe()
        }
    }

    private fun deriveAndVerifyHandshakeKeys(
        cStaticPriv: ByteArray,
        cEphKP: app.agyremote.android.crypto.X25519KeyPair,
        sStaticPub: ByteArray,
        sEphPub: ByteArray,
        deviceId: String,
        challenge: ByteArray,
        tag: ByteArray
    ): SessionKeys {
        val derived = E2eeEngine.deriveClientSession(
            cStaticPriv = cStaticPriv,
            cEphPriv = cEphKP.privateKey,
            sStaticPub = sStaticPub,
            sEphPub = sEphPub,
            challenge = challenge
        )
        val verified = E2eeEngine.verifyHandshakeTag(
            tagKey = derived.tagKey,
            deviceId = deviceId,
            cEphPub = cEphKP.publicKey,
            sEphPub = sEphPub,
            challenge = challenge,
            tag = tag
        )
        derived.tagKey.fill(0)
        if (!verified) {
            derived.wipe()
            throw HandshakeVerificationException("El sıkışma doğrulama etiketi geçersiz")
        }
        return derived
    }

    private fun persistOptionalSessionCookie(rawCookieB64: String?) {
        if (rawCookieB64.isNullOrBlank()) return
        val decoded = decodeBase64Url(rawCookieB64)
        try {
            if (decoded.isNotEmpty()) {
                vault.storeSessionCookie(decoded)
            }
        } finally {
            decoded.fill(0)
        }
    }

    private fun buildActiveSession(
        host: String,
        deviceId: String,
        sessionDto: AuthFinishPlainDto,
        derived: SessionKeys
    ): ActiveClientSession {
        val wsCipher = FrameCipher(
            sid = sessionDto.sid,
            sendKey = derived.clientToServer,
            recvKey = derived.serverToClient,
            sendDir = FrameCipher.DIR_C2S,
            recvDir = FrameCipher.DIR_S2C
        )
        return ActiveClientSession(
            host = host,
            deviceId = deviceId,
            sid = sessionDto.sid,
            resumeToken = sessionDto.resume_token,
            expiresAt = Instant.parse(sessionDto.expires_at),
            rootKeys = derived,
            wsCipher = wsCipher,
            resumeSeq = 0L
        )
    }

    suspend fun resume(session: ActiveClientSession): Result<ActiveClientSession> {
        val nextSeq = session.resumeSeq + 1L
        var resumeC2S: ByteArray? = null
        var resumeS2C: ByteArray? = null
        var resumeCipher: FrameCipher? = null
        var wsC2S: ByteArray? = null
        var wsS2C: ByteArray? = null

        return try {
            val baseUrl = baseUrlBuilder(session.host)
            val rC2S = E2eeEngine.deriveSubkey(session.rootKeys.clientToServer, "agyremote-v1-resume-c2s:${session.sid}")
            val rS2C = E2eeEngine.deriveSubkey(session.rootKeys.serverToClient, "agyremote-v1-resume-s2c:${session.sid}")
            resumeC2S = rC2S
            resumeS2C = rS2C

            val cipher = FrameCipher(
                sid = "resume:${session.sid}",
                sendKey = rC2S,
                recvKey = rS2C
            )
            resumeCipher = cipher

            val proofPlain = buildJsonObject {
                put("resume_token", session.resumeToken)
            }.toString().encodeToByteArray()
            val proofFrame = cipher.encryptWithSeq(nextSeq, proofPlain)

            val reqBody = buildJsonObject {
                put("old_sid", session.sid)
                put("resume_seq", nextSeq)
                put("proof", b64Enc.encodeToString(proofFrame))
            }.toString()

            val respRaw = postJson("$baseUrl/api/v1/auth/resume", reqBody)
            val respDto = json.decodeFromString(FrameDto.serializer(), respRaw)
            val respPlain = cipher.decryptWithSeq(nextSeq, decodeBase64Url(respDto.frame)).decodeToString()
            val resumed = json.decodeFromString(AuthResumePlainDto.serializer(), respPlain)

            val newWsC2S = E2eeEngine.deriveSubkey(session.rootKeys.clientToServer, "agyremote-v1-ws-c2s:${resumed.sid}")
            val newWsS2C = E2eeEngine.deriveSubkey(session.rootKeys.serverToClient, "agyremote-v1-ws-s2c:${resumed.sid}")
            wsC2S = newWsC2S
            wsS2C = newWsS2C

            val newWsCipher = FrameCipher(
                sid = resumed.sid,
                sendKey = newWsC2S,
                recvKey = newWsS2C
            )

            Result.success(
                session.copy(
                    sid = resumed.sid,
                    expiresAt = Instant.parse(resumed.expires_at),
                    wsCipher = newWsCipher,
                    resumeSeq = nextSeq
                )
            )
        } catch (ce: CancellationException) {
            throw ce
        } catch (t: Throwable) {
            Result.failure(t)
        } finally {
            resumeC2S?.fill(0)
            resumeS2C?.fill(0)
            wsC2S?.fill(0)
            wsS2C?.fill(0)
            resumeCipher?.wipe()
        }
    }

    suspend fun logout(session: ActiveClientSession, revokeCookie: Boolean = true) {
        var logoutKey: ByteArray? = null
        var logoutCipher: FrameCipher? = null
        try {
            val baseUrl = baseUrlBuilder(session.host)
            val key = E2eeEngine.deriveSubkey(session.rootKeys.clientToServer, "agyremote-v1-logout:${session.sid}")
            logoutKey = key
            val cipher = FrameCipher(
                sid = "logout:${session.sid}",
                sendKey = key,
                recvKey = ByteArray(E2eeEngine.KEY_SIZE)
            )
            logoutCipher = cipher

            val payload = buildJsonObject {
                put("resume_token", session.resumeToken)
                put("revoke_cookie", revokeCookie)
            }.toString().encodeToByteArray()
            val frame = cipher.encryptWithSeq(0L, payload)
            val reqBody = buildJsonObject {
                put("sid", session.sid)
                put("frame", b64Enc.encodeToString(frame))
            }.toString()

            runCatching {
                postJson("$baseUrl/api/v1/auth/logout", reqBody)
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            // Logout HTTP failure must never prevent local RAM key wiping.
        } finally {
            if (revokeCookie) {
                runCatching { vault.clearSessionCookie() }
            }
            logoutKey?.fill(0)
            logoutCipher?.wipe()
            session.wipe()
        }
    }

    fun buildWsUrl(sid: String, host: String): String {
        val base = baseUrlBuilder(host)
        val wsBase = when {
            base.startsWith("https://") -> "wss://" + base.removePrefix("https://")
            base.startsWith("http://") -> "ws://" + base.removePrefix("http://")
            else -> "wss://$base"
        }
        return "$wsBase/ws?sid=$sid"
    }

    private suspend fun postJson(url: String, body: String): String = suspendCancellableCoroutine { cont ->
        val req = Request.Builder()
            .url(url)
            .post(body.toRequestBody(jsonMediaType))
            .build()
        val call = http.newCall(req)
        cont.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                if (cont.isActive) {
                    cont.resumeWithException(e)
                }
            }

            override fun onResponse(call: Call, response: Response) {
                response.use { resp ->
                    val respBody = runCatching { resp.body?.string().orEmpty() }.getOrElse { e ->
                        if (cont.isActive) {
                            cont.resumeWithException(e)
                        }
                        return
                    }
                    if (!resp.isSuccessful) {
                        if (cont.isActive) {
                            cont.resumeWithException(HttpStatusException(resp.code, respBody))
                        }
                        return
                    }
                    if (cont.isActive) {
                        cont.resume(respBody)
                    }
                }
            }
        })
    }

    private fun decodeBase64Url(input: String): ByteArray {
        val normalized = input.trim().trimEnd('=')
        return b64Dec.decode(normalized)
    }

    private fun parseQueryParams(rawQuery: String): Map<String, String> {
        if (rawQuery.isBlank()) return emptyMap()
        return rawQuery.split("&")
            .mapNotNull { part ->
                val idx = part.indexOf('=')
                if (idx <= 0) return@mapNotNull null
                val k = URLDecoder.decode(part.substring(0, idx), StandardCharsets.UTF_8.name())
                val v = URLDecoder.decode(part.substring(idx + 1), StandardCharsets.UTF_8.name())
                k to v
            }
            .toMap()
    }
}
