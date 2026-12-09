package app.agyremote.android.net

import android.content.Context
import android.content.ContextWrapper
import app.agyremote.android.auth.ActiveClientSession
import app.agyremote.android.auth.CookieMissingException
import app.agyremote.android.auth.CookieRejectedException
import app.agyremote.android.auth.HandshakeVerificationException
import app.agyremote.android.auth.PairingClient
import app.agyremote.android.auth.PairingQrPayload
import app.agyremote.android.auth.PasskeyAuthenticator
import app.agyremote.android.crypto.E2eeEngine
import app.agyremote.android.crypto.FrameCipher
import app.agyremote.android.crypto.IdentityVault
import app.agyremote.android.crypto.PairedIdentity
import app.agyremote.android.service.AgyForegroundService
import app.agyremote.android.service.ForegroundServiceController
import app.agyremote.android.service.NoOpForegroundServiceController
import app.agyremote.android.service.NotificationHelper
import app.agyremote.android.service.SessionController
import app.agyremote.android.service.SessionRuntime
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okio.ByteString
import okio.ByteString.Companion.toByteString
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.time.Instant
import java.util.Base64
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

class SessionLifecycleTest {

    private lateinit var server: MockWebServer
    private lateinit var http: OkHttpClient
    private lateinit var scope: CoroutineScope
    private val json = Json { ignoreUnknownKeys = true }
    private val b64Enc = Base64.getUrlEncoder().withoutPadding()
    private val b64Dec = Base64.getUrlDecoder()
    private val dummyContext: Context = ContextWrapper(null)

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        http = OkHttpClient()
        scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    }

    @After
    fun tearDown() {
        scope.cancel()
        http.connectionPool.evictAll()
        http.dispatcher.executorService.shutdown()
        server.shutdown()
    }

    private class FakeIdentityVault : IdentityVault {
        private var cStaticPriv: ByteArray? = null
        private var serverPub: ByteArray? = null
        private var deviceId: String? = null
        private var host: String? = null
        private var sessionCookie: ByteArray? = null

        override fun storePairingIdentity(
            cStaticPriv: ByteArray,
            serverPub: ByteArray,
            deviceId: String,
            host: String
        ) {
            this.cStaticPriv = cStaticPriv.copyOf()
            this.serverPub = serverPub.copyOf()
            this.deviceId = deviceId
            this.host = host
        }

        override fun loadClientStaticPrivateKey(): ByteArray? = cStaticPriv?.copyOf()
        override fun loadServerPublicKey(): ByteArray? = serverPub?.copyOf()
        override fun loadDeviceId(): String? = deviceId
        override fun loadHost(): String? = host
        override fun loadPairedIdentity(): PairedIdentity? {
            val id = deviceId ?: return null
            val h = host ?: return null
            val sPub = serverPub ?: return null
            if (cStaticPriv == null) return null
            return PairedIdentity(deviceId = id, host = h, serverPub = sPub.copyOf())
        }

        override fun isPaired(): Boolean = loadPairedIdentity() != null

        override fun storeSessionCookie(cookie: ByteArray) {
            sessionCookie?.fill(0)
            sessionCookie = cookie.copyOf()
        }

        override fun loadSessionCookie(): ByteArray? = sessionCookie?.copyOf()

        override fun clearSessionCookie() {
            sessionCookie?.fill(0)
            sessionCookie = null
        }

        override fun wipeAll() {
            cStaticPriv?.fill(0)
            cStaticPriv = null
            serverPub = null
            deviceId = null
            host = null
            clearSessionCookie()
        }
    }

    private class FakePasskeyAuthenticator : PasskeyAuthenticator {
        var createPasskeyCalls = 0
        var getPasskeyCalls = 0
        var lastCreationOptionsJson: String? = null
        var lastRequestOptionsJson: String? = null

        override suspend fun createPasskey(activity: Context, creationOptionsJson: String): String {
            createPasskeyCalls++
            lastCreationOptionsJson = creationOptionsJson
            return """{"id":"cred-1","rawId":"Y3JlZC0x","type":"public-key","response":{"clientDataJSON":"e30","attestationObject":"o2NmbXRkbm9uZQ"}}"""
        }

        override suspend fun getPasskey(activity: Context, requestOptionsJson: String): String {
            getPasskeyCalls++
            lastRequestOptionsJson = requestOptionsJson
            return """{"id":"cred-1","rawId":"Y3JlZC0x","type":"public-key","response":{"clientDataJSON":"e30","authenticatorData":"AAAA","signature":"AAAA","userHandle":"ZGV2LTE"}}"""
        }
    }

    private class FakeForegroundServiceController : ForegroundServiceController {
        var startCalls = 0
        var stopCalls = 0
        var running = false
        override fun start() {
            startCalls++
            running = true
        }

        override fun stop() {
            stopCalls++
            running = false
        }
    }

    @Test
    fun loginAbortsBeforePasskeyWhenHandshakeTagTampered() = runBlocking {
        val vault = FakeIdentityVault()
        val serverKP = E2eeEngine.generateKeyPair()
        val clientKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-tamper-1"
        val hostUrl = server.url("/").toString().trimEnd('/')
        vault.storePairingIdentity(clientKP.privateKey, serverKP.publicKey, deviceId, hostUrl)

        val passkeyAuth = FakePasskeyAuthenticator()
        val pairingClient = PairingClient(http, vault, passkeyAuth) { host ->
            if (host.startsWith("http://") || host.startsWith("https://")) host else "https://$host"
        }

        val sEphKP = E2eeEngine.generateKeyPair()
        val challenge = ByteArray(32) { (it + 10).toByte() }
        val tamperedTag = ByteArray(32) { 0x7F }

        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody(
                    buildJsonObject {
                        put("handshake_id", "hs-1")
                        put("s_eph", b64Enc.encodeToString(sEphKP.publicKey))
                        put(
                            "webauthn_options",
                            buildJsonObject {
                                put("challenge", b64Enc.encodeToString(challenge))
                                put("rpId", "rc.example.com")
                            }
                        )
                        put("handshake_tag", b64Enc.encodeToString(tamperedTag))
                    }.toString()
                )
        )

        val result = pairingClient.login(dummyContext)
        assertTrue("login should fail on tampered handshake_tag", result.isFailure)
        assertTrue(
            "expected HandshakeVerificationException, got ${result.exceptionOrNull()}",
            result.exceptionOrNull() is HandshakeVerificationException
        )
        assertEquals(
            "PasskeyManager.getPasskey MUST NEVER be called when handshake_tag fails",
            0,
            passkeyAuth.getPasskeyCalls
        )
    }

    @Test
    fun lockedNotificationsNeverExposeCommandsOrRepoNames() {
        val (title, body) = NotificationHelper.formatText(
            kind = "permission_request",
            detail = "rm -rf /tmp && repo=demo-repo",
            isLocked = true
        )
        assertEquals("AgyRemote", title)
        assertEquals("Onay bekleniyor", body)
        assertFalse(body.contains("rm", ignoreCase = true))
        assertFalse(body.contains("demo-repo", ignoreCase = true))
        assertFalse(body.contains("/tmp", ignoreCase = true))

        val (_, doneBody) = NotificationHelper.formatNotification("turn_done", "Refactored secret.kt", isLocked = true)
        assertEquals("Ajan yanıtladı", doneBody)
        assertFalse(doneBody.contains("secret.kt"))

        val (_, swapBody) = NotificationHelper.formatNotification("swap_notice", "user@example.com", isLocked = true)
        assertEquals("Hesap değiştirildi", swapBody)
        assertFalse(swapBody.contains("example.com"))

        val (_, desktopBody) = NotificationHelper.formatNotification("desktop_finished", "Private repo title", isLocked = true)
        assertEquals("Masaüstü oturumu bitti", desktopBody)
        assertFalse(desktopBody.contains("Private repo"))

        val (unlockedTitle, unlockedBody) = NotificationHelper.formatNotification(
            kind = "permission_request",
            detail = "git status",
            isLocked = false
        )
        assertEquals("Onay bekleniyor", unlockedTitle)
        assertEquals("git status", unlockedBody)
    }

    @Test
    fun parseQrAcceptsJsonAndDeepLinkUri() {
        val sPub = ByteArray(32) { 0x11 }
        val token = ByteArray(32) { 0x22 }
        val sPubB64 = b64Enc.encodeToString(sPub)
        val tokenB64 = b64Enc.encodeToString(token)

        val dummyVault = FakeIdentityVault()
        val client = PairingClient(http, dummyVault, FakePasskeyAuthenticator())

        val jsonQr = """{"v":1,"host":"rc.example.com","server_pub":"$sPubB64","pair_token":"$tokenB64"}"""
        val parsedJson = client.parseQr(jsonQr).getOrThrow()
        assertEquals(1, parsedJson.v)
        assertEquals("rc.example.com", parsedJson.host)
        assertTrue(parsedJson.serverPub.contentEquals(sPub))
        assertTrue(parsedJson.pairToken.contentEquals(token))

        val uriQr = "agyremote://pair?v=1&host=rc.example.com&server_pub=$sPubB64&pair_token=$tokenB64"
        val parsedUri = client.parseQr(uriQr).getOrThrow()
        assertEquals(parsedJson.v, parsedUri.v)
        assertEquals(parsedJson.host, parsedUri.host)
        assertTrue(parsedUri.serverPub.contentEquals(sPub))
        assertTrue(parsedUri.pairToken.contentEquals(token))
    }

    @Test
    fun autoLockRespectsForegroundServiceVsHardDisconnect() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-lock-1"
        val hostUrl = server.url("/").toString().trimEnd('/')

        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val passkeyAuth = FakePasskeyAuthenticator()
        val pairingClient = PairingClient(http, vault, passkeyAuth) { it }

        val logoutPathsCalled = CopyOnWriteArrayList<String>()
        val activeServerCiphers = mutableMapOf<String, FrameCipher>()
        var rootC2s: ByteArray? = null
        var rootS2c: ByteArray? = null
        val resumeToken = "rt-lock-test"
        var sidCounter = 0

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when {
                    path == "/api/v1/auth/begin" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val cEphPub = b64Dec.decode(reqObj.getValue("c_eph").jsonPrimitive.content)
                        val sEphKP = E2eeEngine.generateKeyPair()
                        val challenge = ByteArray(32) { 0x33 }
                        val serverKeys = E2eeEngine.deriveClientSession(
                            cStaticPriv = serverStaticKP.privateKey,
                            cEphPriv = sEphKP.privateKey,
                            sStaticPub = clientStaticKP.publicKey,
                            sEphPub = cEphPub,
                            challenge = challenge
                        )
                        // Note: deriveClientSession(serverPriv, sEphPriv, clientPub, cEphPub):
                        // dh1 = X25519(sEphPriv, clientPub) -> matches client's dh2 = X25519(cStaticPriv, sEphPub)
                        // dh2 = X25519(serverPriv, cEphPub) -> matches client's dh1 = X25519(cEphPriv, sStaticPub)
                        // Let's use explicit server-side 3-DH matching protocol.md!
                        val serverDerived = deriveServerSessionKeys(
                            sStaticPriv = serverStaticKP.privateKey,
                            sEphPriv = sEphKP.privateKey,
                            cStaticPub = clientStaticKP.publicKey,
                            cEphPub = cEphPub,
                            challenge = challenge
                        )
                        rootC2s = serverDerived.clientToServer
                        rootS2c = serverDerived.serverToClient
                        val hsId = "hs-${++sidCounter}"
                        activeServerCiphers["hs:$hsId"] = FrameCipher(
                            sid = hsId,
                            sendKey = serverDerived.serverToClient,
                            recvKey = serverDerived.clientToServer,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val tag = E2eeEngine.computeHandshakeTag(
                            tagKey = serverDerived.tagKey,
                            deviceId = deviceId,
                            cEphPub = cEphPub,
                            sEphPub = sEphKP.publicKey,
                            challenge = challenge
                        )
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject {
                                put("handshake_id", hsId)
                                put("s_eph", b64Enc.encodeToString(sEphKP.publicKey))
                                put("webauthn_options", buildJsonObject {
                                    put("challenge", b64Enc.encodeToString(challenge))
                                })
                                put("handshake_tag", b64Enc.encodeToString(tag))
                            }.toString()
                        )
                    }
                    path == "/api/v1/auth/finish" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val hsId = reqObj.getValue("handshake_id").jsonPrimitive.content
                        val hsCipher = activeServerCiphers.getValue("hs:$hsId")
                        val frameBytes = b64Dec.decode(reqObj.getValue("frame").jsonPrimitive.content)
                        hsCipher.decryptWithSeq(0L, frameBytes)

                        val sid = "sid-$sidCounter"
                        activeServerCiphers[sid] = FrameCipher(
                            sid = sid,
                            sendKey = rootS2c!!,
                            recvKey = rootC2s!!,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val respPlain = buildJsonObject {
                            put("sid", sid)
                            put("resume_token", resumeToken)
                            put("expires_at", Instant.now().plusSeconds(3600).toString())
                        }.toString().encodeToByteArray()
                        val respFrame = hsCipher.encryptWithSeq(0L, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject {
                                put("frame", b64Enc.encodeToString(respFrame))
                            }.toString()
                        )
                    }
                    path.startsWith("/ws") -> {
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    path == "/api/v1/auth/logout" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val sid = reqObj.getValue("sid").jsonPrimitive.content
                        val frameBytes = b64Dec.decode(reqObj.getValue("frame").jsonPrimitive.content)
                        val logoutKey = E2eeEngine.deriveSubkey(rootC2s!!, "agyremote-v1-logout:$sid")
                        val logoutCipher = FrameCipher(
                            sid = "logout:$sid",
                            sendKey = ByteArray(32),
                            recvKey = logoutKey,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val pt = json.parseToJsonElement(
                            logoutCipher.decryptWithSeq(0L, frameBytes).decodeToString()
                        ).jsonObject
                        assertEquals(resumeToken, pt.getValue("resume_token").jsonPrimitive.content)
                        logoutPathsCalled.add(sid)
                        MockResponse().setResponseCode(200).setBody("""{"ok":true}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val wsClient = E2eeWebSocketClient(http, pairingClient, scope)
        val fgController = FakeForegroundServiceController()
        val controller = SessionController(pairingClient, wsClient, fgController, scope)

        // Case A: ForegroundService = ON -> lockUi keeps WS connected and skips /auth/logout
        val sessionA = pairingClient.login(dummyContext).getOrThrow()
        controller.setForegroundServiceEnabled(true)
        controller.onLoginSuccess(sessionA)
        withTimeout(3000) {
            wsClient.connectionState.first { it == ConnectionState.CONNECTED }
        }
        assertFalse(controller.uiLocked.value)
        assertTrue(fgController.running)

        controller.lockUi()
        assertTrue(controller.uiLocked.value)
        assertEquals(ConnectionState.CONNECTED, wsClient.connectionState.value)
        assertTrue(logoutPathsCalled.isEmpty())

        // Case C: disconnectAndLock() always disconnects, calls /auth/logout, wipes keys, stops service
        controller.disconnectAndLock()
        assertTrue(controller.uiLocked.value)
        assertEquals(ConnectionState.DISCONNECTED, wsClient.connectionState.value)
        assertEquals(listOf(sessionA.sid), logoutPathsCalled.toList())
        assertFalse(fgController.running)
        assertTrue(sessionA.rootKeys.clientToServer.all { it == 0.toByte() })
        assertThrows(IllegalStateException::class.java) {
            sessionA.wsCipher.encrypt("after-wipe".encodeToByteArray())
        }

        // Case B: ForegroundService = OFF -> lockUi() performs hard disconnect + logout + wipe
        logoutPathsCalled.clear()
        val sessionB = pairingClient.login(dummyContext).getOrThrow()
        controller.setForegroundServiceEnabled(false)
        controller.onLoginSuccess(sessionB)
        withTimeout(3000) {
            wsClient.connectionState.first { it == ConnectionState.CONNECTED }
        }

        controller.lockUi()
        assertTrue(controller.uiLocked.value)
        assertEquals(ConnectionState.DISCONNECTED, wsClient.connectionState.value)
        assertEquals(listOf(sessionB.sid), logoutPathsCalled.toList())
        assertTrue(sessionB.rootKeys.clientToServer.all { it == 0.toByte() })
    }

    @Test
    fun reconnectRequestsReplayFromLastEventId() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-replay-1"
        val hostUrl = server.url("/").toString().trimEnd('/')

        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        val cEphKP = E2eeEngine.generateKeyPair()
        val sEphKP = E2eeEngine.generateKeyPair()
        val challenge = ByteArray(32) { 0x44 }
        val serverKeys = deriveServerSessionKeys(
            sStaticPriv = serverStaticKP.privateKey,
            sEphPriv = sEphKP.privateKey,
            cStaticPub = clientStaticKP.publicKey,
            cEphPub = cEphKP.publicKey,
            challenge = challenge
        )
        val clientKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = cEphKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = sEphKP.publicKey,
            challenge = challenge
        )

        val initialSid = "sid-init-1"
        val rotatedSid = "sid-rot-2"
        val resumeToken = "rt-replay-test"
        val initialClientCipher = FrameCipher(initialSid, clientKeys.clientToServer, clientKeys.serverToClient)
        val initialServerCipher = FrameCipher(
            sid = initialSid,
            sendKey = serverKeys.serverToClient,
            recvKey = serverKeys.clientToServer,
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )

        val replayRequestReceived = CopyOnWriteArrayList<JsonObject>()
        val wsConnectionCount = AtomicInteger(0)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when {
                    path == "/ws?sid=$initialSid" -> {
                        wsConnectionCount.incrementAndGet()
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                val pushJson = """
                                    {
                                      "type":"event",
                                      "name":"acp.event",
                                      "event":{
                                        "event_id":42,
                                        "session_id":"conv-1",
                                        "thread_id":"thr-01",
                                        "timestamp":"2026-12-08T19:00:00Z",
                                        "kind":"text_delta",
                                        "payload":{"delta":"Hi","text":"Hi"}
                                      }
                                    }
                                """.trimIndent()
                                val encrypted = initialServerCipher.encrypt(pushJson.encodeToByteArray())
                                webSocket.send(encrypted.toByteString())
                                // Simulate network drop shortly after delivering event_id=42
                                scope.launch {
                                    delay(150)
                                    webSocket.close(1011, "network drop")
                                }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    path == "/api/v1/auth/resume" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val oldSid = reqObj.getValue("old_sid").jsonPrimitive.content
                        val resumeSeq = reqObj.getValue("resume_seq").jsonPrimitive.long
                        assertEquals(initialSid, oldSid)
                        assertEquals(1L, resumeSeq)

                        val resumeC2S = E2eeEngine.deriveSubkey(serverKeys.clientToServer, "agyremote-v1-resume-c2s:$oldSid")
                        val resumeS2C = E2eeEngine.deriveSubkey(serverKeys.serverToClient, "agyremote-v1-resume-s2c:$oldSid")
                        val resumeCipher = FrameCipher(
                            sid = "resume:$oldSid",
                            sendKey = resumeS2C,
                            recvKey = resumeC2S,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val proofPlain = resumeCipher.decryptWithSeq(
                            resumeSeq,
                            b64Dec.decode(reqObj.getValue("proof").jsonPrimitive.content)
                        ).decodeToString()
                        assertTrue(proofPlain.contains(resumeToken))

                        val respPlain = buildJsonObject {
                            put("sid", rotatedSid)
                            put("expires_at", Instant.now().plusSeconds(3600).toString())
                        }.toString().encodeToByteArray()
                        val respFrame = resumeCipher.encryptWithSeq(resumeSeq, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject {
                                put("frame", b64Enc.encodeToString(respFrame))
                            }.toString()
                        )
                    }
                    path == "/ws?sid=$rotatedSid" -> {
                        wsConnectionCount.incrementAndGet()
                        val wsC2S = E2eeEngine.deriveSubkey(serverKeys.clientToServer, "agyremote-v1-ws-c2s:$rotatedSid")
                        val wsS2C = E2eeEngine.deriveSubkey(serverKeys.serverToClient, "agyremote-v1-ws-s2c:$rotatedSid")
                        val rotServerCipher = FrameCipher(
                            sid = rotatedSid,
                            sendKey = wsS2C,
                            recvKey = wsC2S,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }

                            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                                val plain = rotServerCipher.decrypt(bytes.toByteArray()).decodeToString()
                                val reqObj = json.parseToJsonElement(plain).jsonObject
                                if (reqObj["method"]?.jsonPrimitive?.content == "replay") {
                                    replayRequestReceived.add(reqObj)
                                    val resp = """
                                        {
                                          "type":"response",
                                          "id":"${reqObj.getValue("id").jsonPrimitive.content}",
                                          "result":{
                                            "events":[
                                              {
                                                "event_id":43,
                                                "session_id":"conv-1",
                                                "thread_id":"thr-01",
                                                "timestamp":"2026-12-08T19:00:01Z",
                                                "kind":"text_delta",
                                                "payload":{"delta":"!","text":"!"}
                                              }
                                            ]
                                          }
                                        }
                                    """.trimIndent()
                                    webSocket.send(rotServerCipher.encrypt(resp.encodeToByteArray()).toByteString())
                                }
                            }
                        })
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val session = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = initialSid,
            resumeToken = resumeToken,
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys,
            wsCipher = initialClientCipher
        )
        val wsClient = E2eeWebSocketClient(http, pairingClient, scope)
        val receivedEvents = CopyOnWriteArrayList<RpcEvent>()
        val collectJob = scope.launch {
            wsClient.events.collect { receivedEvents.add(it) }
        }

        wsClient.connect(session)
        withTimeout(5000) {
            while (replayRequestReceived.isEmpty()) {
                delay(50)
            }
        }
        // Allow replayed event #43 delivery
        withTimeout(3000) {
            while (receivedEvents.count { it is RpcEvent.Acp && it.event.eventId == 43L } == 0) {
                delay(50)
            }
        }
        collectJob.cancel()
        wsClient.disconnect()

        assertTrue(wsConnectionCount.get() >= 2)
        val replayReq = replayRequestReceived.first()
        val params = replayReq.getValue("params").jsonObject
        assertEquals("thr-01", params.getValue("thread_id").jsonPrimitive.content)
        assertEquals(42L, params.getValue("after_event_id").jsonPrimitive.long)
    }

    @Test
    fun fullPairingRoundTripSealsEnvelopesAndStoresIdentity() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val pairToken = ByteArray(32) { (it + 5).toByte() }
        val hostUrl = server.url("/").toString().trimEnd('/')
        val vault = FakeIdentityVault()
        val passkeyAuth = FakePasskeyAuthenticator()
        val client = PairingClient(http, vault, passkeyAuth) { it }

        val qr = PairingQrPayload(
            v = 1,
            host = hostUrl,
            serverPub = serverStaticKP.publicKey,
            pairToken = pairToken
        )

        var capturedClientPub: ByteArray? = null
        val assignedDeviceId = "dev-paired-99"
        val assignedPairSessionId = "ps-99"

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                val envBytes = b64Dec.decode(reqObj.getValue("envelope").jsonPrimitive.content)
                val opened = E2eeEngine.openPairing(serverStaticKP.privateKey, pairToken, envBytes).decodeToString()
                val inner = json.parseToJsonElement(opened).jsonObject

                return when (request.path) {
                    "/api/v1/pair/begin" -> {
                        assertEquals("Pixel 9 Pro", inner.getValue("device_name").jsonPrimitive.content)
                        val cPub = b64Dec.decode(inner.getValue("device_pub").jsonPrimitive.content)
                        capturedClientPub = cPub
                        val respPlain = buildJsonObject {
                            put("pair_session_id", assignedPairSessionId)
                            put("device_id", assignedDeviceId)
                            put(
                                "webauthn_options",
                                buildJsonObject {
                                    put("challenge", b64Enc.encodeToString(ByteArray(32) { 0x61 }))
                                    put("rp", buildJsonObject { put("id", "rc.example.com") })
                                }
                            )
                        }.toString().encodeToByteArray()
                        val respEnv = E2eeEngine.sealPairing(cPub, pairToken, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject { put("envelope", b64Enc.encodeToString(respEnv)) }.toString()
                        )
                    }
                    "/api/v1/pair/finish" -> {
                        assertEquals(assignedPairSessionId, inner.getValue("pair_session_id").jsonPrimitive.content)
                        assertNotNull(inner["attestation"])
                        val respPlain = buildJsonObject {
                            put("device_id", assignedDeviceId)
                            put("paired_at", Instant.now().toString())
                        }.toString().encodeToByteArray()
                        val respEnv = E2eeEngine.sealPairing(capturedClientPub!!, pairToken, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject { put("envelope", b64Enc.encodeToString(respEnv)) }.toString()
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val result = client.pair(dummyContext, qr, "Pixel 9 Pro")
        assertTrue("pair should succeed: ${result.exceptionOrNull()}", result.isSuccess)
        assertEquals(1, passkeyAuth.createPasskeyCalls)
        assertFalse(passkeyAuth.lastCreationOptionsJson!!.contains(""""publicKey":"""))

        val stored = vault.loadPairedIdentity()
        assertNotNull(stored)
        assertEquals(assignedDeviceId, stored!!.deviceId)
        assertEquals(hostUrl, stored.host)
        assertTrue(stored.serverPub.contentEquals(serverStaticKP.publicKey))
        val storedPriv = vault.loadClientStaticPrivateKey()!!
        assertTrue(E2eeEngine.publicFromPrivate(storedPriv).contentEquals(capturedClientPub!!))
    }

    @Test
    fun rpcModelsRoundTripProtocolPayloads() {
        val snapJson = """
            {
              "snapshot":{
                "active_email":"a@example.com",
                "pro_accounts":[{"email":"a@example.com","masked_email":"a***@example.com","is_pro":true,"active":true,"groups":[]}],
                "free_accounts":[],
                "auto_swap":{"enabled":true,"mode":"auto","circuit_open":false,"swaps_1h":1,"max_swaps_per_hour":6},
                "recommended_email":"b@example.com",
                "fetched_at":"2026-12-08T19:00:00Z"
              }
            }
        """.trimIndent()
        val snapRes = json.decodeFromString(SwapSnapshotResult.serializer(), snapJson)
        assertEquals("a@example.com", snapRes.snapshot.activeEmail)
        assertTrue(snapRes.snapshot.autoSwap.enabled)

        val desktopUpdJson = """
            {
              "conv_id":"conv-uuid-1",
              "entry":{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-08T19:00:00Z","content":"Merhaba"},
              "turn_finished":true
            }
        """.trimIndent()
        val desktopUpd = json.decodeFromString(DesktopUpdateEvent.serializer(), desktopUpdJson)
        assertEquals("conv-uuid-1", desktopUpd.convId)
        assertTrue(desktopUpd.turnFinished)
        assertEquals("Merhaba", desktopUpd.entry.content)
    }

    @Test
    fun foregroundServiceStopsCleanlyWhenSessionRuntimeIsNull() {
        val outcomeNull = AgyForegroundService.evaluateStart(action = AgyForegroundService.ACTION_START, controller = null)
        assertEquals(AgyForegroundService.StartAction.STOP_MISSING_SESSION, outcomeNull.action)
        assertEquals(android.app.Service.START_NOT_STICKY, outcomeNull.startMode)

        val dummyVault = FakeIdentityVault()
        val pairingClient = PairingClient(http, dummyVault, FakePasskeyAuthenticator())
        val wsClient = E2eeWebSocketClient(http, pairingClient, scope)
        val controller = SessionController(pairingClient, wsClient, NoOpForegroundServiceController, scope)
        val outcomeActive = AgyForegroundService.evaluateStart(action = AgyForegroundService.ACTION_START, controller = controller)
        assertEquals(AgyForegroundService.StartAction.RUN_ACTIVE_SESSION, outcomeActive.action)
        assertEquals(android.app.Service.START_NOT_STICKY, outcomeActive.startMode)
    }

    @Test
    fun immediateOnOpenBeforeNewWebSocketReturnsDoesNotDropSocketAsStale() = runBlocking {
        val dummyVault = FakeIdentityVault()
        val pairingClient = PairingClient(http, dummyVault, FakePasskeyAuthenticator())
        val serverKeys = E2eeEngine.generateKeyPair()
        val clientKeys = E2eeEngine.generateKeyPair()
        val sessionKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = clientKeys.privateKey,
            cEphPriv = clientKeys.privateKey,
            sStaticPub = serverKeys.publicKey,
            sEphPub = serverKeys.publicKey,
            challenge = ByteArray(32) { 0x55 }
        )
        val sid = "sid-sync-open"
        val clientCipher = FrameCipher(sid, sessionKeys.clientToServer, sessionKeys.serverToClient)
        val serverCipher = FrameCipher(
            sid = sid,
            sendKey = sessionKeys.serverToClient,
            recvKey = sessionKeys.clientToServer,
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )
        val session = ActiveClientSession(
            host = "rc.example.com",
            deviceId = "dev-sync-1",
            sid = sid,
            resumeToken = "rt-sync",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = sessionKeys,
            wsCipher = clientCipher
        )

        var closeCalls = 0
        var capturedListener: WebSocketListener? = null
        val sentFrames = CopyOnWriteArrayList<ByteString>()

        lateinit var fakeWs: WebSocket
        fakeWs = object : WebSocket {
            override fun request(): okhttp3.Request = okhttp3.Request.Builder().url("wss://rc.example.com/ws?sid=$sid").build()
            override fun queueSize(): Long = 0L
            override fun send(text: String): Boolean = false
            override fun send(bytes: ByteString): Boolean {
                sentFrames.add(bytes)
                val plain = serverCipher.decrypt(bytes.toByteArray()).decodeToString()
                val reqObj = json.parseToJsonElement(plain).jsonObject
                val id = reqObj.getValue("id").jsonPrimitive.content
                val respBytes = serverCipher.encrypt("""{"type":"response","id":"$id","result":{"ok":true}}""".encodeToByteArray())
                capturedListener?.onMessage(fakeWs, respBytes.toByteString())
                return true
            }
            override fun close(code: Int, reason: String?): Boolean {
                closeCalls++
                return true
            }
            override fun cancel() {
                closeCalls++
            }
        }

        val wsClient = E2eeWebSocketClient(
            http = http,
            pairingClient = pairingClient,
            scope = scope,
            webSocketFactory = { req, listener ->
                capturedListener = listener
                val resp = Response.Builder()
                    .request(req)
                    .protocol(okhttp3.Protocol.HTTP_1_1)
                    .code(101)
                    .message("Switching Protocols")
                    .build()
                // Simulate OkHttp invoking onOpen synchronously before newWebSocket returns
                listener.onOpen(fakeWs, resp)
                fakeWs
            }
        )

        wsClient.connect(session)
        assertEquals(ConnectionState.CONNECTED, wsClient.connectionState.value)
        assertEquals(0, closeCalls)

        val rpcResult = wsClient.rpc("sessions.list")
        assertTrue("RPC should succeed on synchronously opened socket", rpcResult.isSuccess)
        assertEquals(1, sentFrames.size)

        wsClient.disconnect()
    }

    @Test
    fun http401OnResumeInvalidatesSessionStopsForegroundServiceAndLocksUi() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-401-1"
        val hostUrl = server.url("/").toString().trimEnd('/')

        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        val cEphKP = E2eeEngine.generateKeyPair()
        val sEphKP = E2eeEngine.generateKeyPair()
        val challenge = ByteArray(32) { 0x21 }
        val clientKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = cEphKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = sEphKP.publicKey,
            challenge = challenge
        )
        val sid = "sid-401-init"
        val clientCipher = FrameCipher(sid, clientKeys.clientToServer, clientKeys.serverToClient)
        val session = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = sid,
            resumeToken = "rt-401",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys,
            wsCipher = clientCipher
        )

        val resumeCalled = CountDownLatch(1)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when {
                    path.startsWith("/ws") -> {
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                scope.launch {
                                    delay(50)
                                    webSocket.close(1011, "drop")
                                }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    path == "/api/v1/auth/resume" -> {
                        resumeCalled.countDown()
                        MockResponse().setResponseCode(401).setBody("""{"error":"revoked"}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val wsClient = E2eeWebSocketClient(http, pairingClient, scope)
        val fgController = FakeForegroundServiceController()
        val controller = SessionController(pairingClient, wsClient, fgController, scope)
        controller.setForegroundServiceEnabled(true)
        controller.onLoginSuccess(session)

        assertFalse(controller.uiLocked.value)
        assertTrue(fgController.running)
        assertTrue("resume should be attempted", resumeCalled.await(5, TimeUnit.SECONDS))

        withTimeout(3000) {
            while (!controller.uiLocked.value || fgController.running || controller.activeSession.value != null) {
                delay(25)
            }
        }
        assertTrue(controller.uiLocked.value)
        assertFalse(fgController.running)
        assertNull(controller.activeSession.value)
        assertNull(wsClient.currentSession)
        assertEquals(ConnectionState.DISCONNECTED, wsClient.connectionState.value)
    }

    @Test
    fun disconnectAndLockCancelsInflightResumeWithoutRace() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cancel-1"
        val hostUrl = server.url("/").toString().trimEnd('/')

        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        val cEphKP = E2eeEngine.generateKeyPair()
        val sEphKP = E2eeEngine.generateKeyPair()
        val challenge = ByteArray(32) { 0x31 }
        val clientKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = cEphKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = sEphKP.publicKey,
            challenge = challenge
        )
        val sid = "sid-cancel-init"
        val clientCipher = FrameCipher(sid, clientKeys.clientToServer, clientKeys.serverToClient)
        val session = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = sid,
            resumeToken = "rt-cancel",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys,
            wsCipher = clientCipher
        )

        val resumeStarted = CountDownLatch(1)
        val logoutCalled = CountDownLatch(1)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when {
                    path.startsWith("/ws") -> {
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                scope.launch {
                                    delay(40)
                                    webSocket.close(1011, "drop")
                                }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    path == "/api/v1/auth/resume" -> {
                        resumeStarted.countDown()
                        // Slow response: cancellation-aware postJson must abort immediately on disconnectAndLock()
                        MockResponse()
                            .setResponseCode(200)
                            .setBody("""{"frame":"AAAA"}""")
                            .setHeadersDelay(2500, TimeUnit.MILLISECONDS)
                    }
                    path == "/api/v1/auth/logout" -> {
                        logoutCalled.countDown()
                        MockResponse().setResponseCode(200).setBody("""{"ok":true}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val wsClient = E2eeWebSocketClient(http, pairingClient, scope)
        val fgController = FakeForegroundServiceController()
        val controller = SessionController(pairingClient, wsClient, fgController, scope)
        controller.onLoginSuccess(session)

        assertTrue("in-flight resume should start", resumeStarted.await(5, TimeUnit.SECONDS))

        // Must cancel the 2.5-second resume HTTP request and finish quickly (<1s)
        withTimeout(1000) {
            controller.disconnectAndLock()
        }
        assertTrue("logout should be sent", logoutCalled.await(2, TimeUnit.SECONDS))
        assertTrue(controller.uiLocked.value)
        assertNull(controller.activeSession.value)
        assertNull(wsClient.currentSession)
        assertFalse(fgController.running)
        assertEquals(ConnectionState.DISCONNECTED, wsClient.connectionState.value)
    }

    @Test
    fun sendEncryptedRpcNeverMixesCipherAcrossSocketRotation() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cipher-race-1"
        val hostUrl = server.url("/").toString().trimEnd('/')

        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        val cEphKP = E2eeEngine.generateKeyPair()
        val sEphKP = E2eeEngine.generateKeyPair()
        val challenge = ByteArray(32) { 0x62 }
        val serverKeys = deriveServerSessionKeys(
            sStaticPriv = serverStaticKP.privateKey,
            sEphPriv = sEphKP.privateKey,
            cStaticPub = clientStaticKP.publicKey,
            cEphPub = cEphKP.publicKey,
            challenge = challenge
        )
        val clientKeys = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = cEphKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = sEphKP.publicKey,
            challenge = challenge
        )

        val oldSid = "sid-race-old"
        val newSid = "sid-race-new"
        val oldClientCipher = FrameCipher(oldSid, clientKeys.clientToServer, clientKeys.serverToClient)
        val oldServerCipher = FrameCipher(
            sid = oldSid,
            sendKey = serverKeys.serverToClient,
            recvKey = serverKeys.clientToServer,
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )
        val newServerCipher = FrameCipher(
            sid = newSid,
            sendKey = E2eeEngine.deriveSubkey(serverKeys.serverToClient, "agyremote-v1-ws-s2c:$newSid"),
            recvKey = E2eeEngine.deriveSubkey(serverKeys.clientToServer, "agyremote-v1-ws-c2s:$newSid"),
            sendDir = FrameCipher.DIR_S2C,
            recvDir = FrameCipher.DIR_C2S
        )

        val oldSocketErrors = CopyOnWriteArrayList<Throwable>()
        val newSocketErrors = CopyOnWriteArrayList<Throwable>()
        val newSocketReady = CountDownLatch(1)
        val newSocketMessages = AtomicInteger(0)

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path ?: ""
                return when {
                    path == "/ws?sid=$oldSid" -> {
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                                runCatching {
                                    val plain = oldServerCipher.decrypt(bytes.toByteArray()).decodeToString()
                                    val reqObj = json.parseToJsonElement(plain).jsonObject
                                    val id = reqObj.getValue("id").jsonPrimitive.content
                                    val resp = """{"type":"response","id":"$id","result":{"ok":true}}"""
                                    webSocket.send(oldServerCipher.encrypt(resp.encodeToByteArray()).toByteString())
                                }.onFailure { oldSocketErrors.add(it) }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    path == "/api/v1/auth/resume" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val resumeSeq = reqObj.getValue("resume_seq").jsonPrimitive.long
                        val resumeC2S = E2eeEngine.deriveSubkey(serverKeys.clientToServer, "agyremote-v1-resume-c2s:$oldSid")
                        val resumeS2C = E2eeEngine.deriveSubkey(serverKeys.serverToClient, "agyremote-v1-resume-s2c:$oldSid")
                        val resumeCipher = FrameCipher(
                            sid = "resume:$oldSid",
                            sendKey = resumeS2C,
                            recvKey = resumeC2S,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        resumeCipher.decryptWithSeq(resumeSeq, b64Dec.decode(reqObj.getValue("proof").jsonPrimitive.content))
                        val respPlain = buildJsonObject {
                            put("sid", newSid)
                            put("expires_at", Instant.now().plusSeconds(3600).toString())
                        }.toString().encodeToByteArray()
                        val respFrame = resumeCipher.encryptWithSeq(resumeSeq, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject { put("frame", b64Enc.encodeToString(respFrame)) }.toString()
                        )
                    }
                    path == "/ws?sid=$newSid" -> {
                        MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                newSocketReady.countDown()
                            }

                            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                                runCatching {
                                    val plain = newServerCipher.decrypt(bytes.toByteArray()).decodeToString()
                                    val reqObj = json.parseToJsonElement(plain).jsonObject
                                    val id = reqObj.getValue("id").jsonPrimitive.content
                                    if (reqObj["method"]?.jsonPrimitive?.content == "ping.test") {
                                        newSocketMessages.incrementAndGet()
                                    }
                                    val resp = """{"type":"response","id":"$id","result":{"ok":true}}"""
                                    webSocket.send(newServerCipher.encrypt(resp.encodeToByteArray()).toByteString())
                                }.onFailure { newSocketErrors.add(it) }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                webSocket.close(code, reason)
                            }
                        })
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val session = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = oldSid,
            resumeToken = "rt-race",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys,
            wsCipher = oldClientCipher
        )
        val wsClient = E2eeWebSocketClient(http, pairingClient, scope, rpcTimeoutMs = 2000L)
        wsClient.connect(session)
        withTimeout(3000) {
            wsClient.connectionState.first { it == ConnectionState.CONNECTED }
        }

        val stopSending = AtomicInteger(0)
        val senderJob = scope.launch {
            while (stopSending.get() == 0) {
                wsClient.rpc("ping.test")
                delay(5)
            }
        }

        delay(40)
        wsClient.notifyNetworkChanged()
        assertTrue("rotated socket should open", newSocketReady.await(5, TimeUnit.SECONDS))
        withTimeout(3000) {
            while (newSocketMessages.get() < 2) {
                delay(15)
            }
        }
        stopSending.set(1)
        senderJob.join()
        wsClient.disconnect()

        assertTrue("old socket received cipher mismatch: $oldSocketErrors", oldSocketErrors.isEmpty())
        assertTrue("new socket received cipher mismatch: $newSocketErrors", newSocketErrors.isEmpty())
    }

    @Test
    fun passkeyLoginStoresSessionCookieInVault() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cookie-save-1"
        val hostUrl = server.url("/").toString().trimEnd('/')
        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
        }
        val passkeyAuth = FakePasskeyAuthenticator()
        val pairingClient = PairingClient(http, vault, passkeyAuth) { it }

        val rawCookie = ByteArray(32) { (it + 7).toByte() }
        val cookieB64 = b64Enc.encodeToString(rawCookie)
        var hsCipher: FrameCipher? = null

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/v1/auth/begin" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        val cEphPub = b64Dec.decode(reqObj.getValue("c_eph").jsonPrimitive.content)
                        val sEphKP = E2eeEngine.generateKeyPair()
                        val challenge = ByteArray(32) { 0x1A }
                        val serverDerived = deriveServerSessionKeys(
                            sStaticPriv = serverStaticKP.privateKey,
                            sEphPriv = sEphKP.privateKey,
                            cStaticPub = clientStaticKP.publicKey,
                            cEphPub = cEphPub,
                            challenge = challenge
                        )
                        hsCipher = FrameCipher(
                            sid = "hs-cookie-save",
                            sendKey = serverDerived.serverToClient,
                            recvKey = serverDerived.clientToServer,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val tag = E2eeEngine.computeHandshakeTag(
                            tagKey = serverDerived.tagKey,
                            deviceId = deviceId,
                            cEphPub = cEphPub,
                            sEphPub = sEphKP.publicKey,
                            challenge = challenge
                        )
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject {
                                put("handshake_id", "hs-cookie-save")
                                put("s_eph", b64Enc.encodeToString(sEphKP.publicKey))
                                put("webauthn_options", buildJsonObject {
                                    put("challenge", b64Enc.encodeToString(challenge))
                                })
                                put("handshake_tag", b64Enc.encodeToString(tag))
                            }.toString()
                        )
                    }
                    "/api/v1/auth/finish" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        hsCipher!!.decryptWithSeq(0L, b64Dec.decode(reqObj.getValue("frame").jsonPrimitive.content))
                        val respPlain = buildJsonObject {
                            put("sid", "sid-cookie-save")
                            put("resume_token", "rt-cookie-save")
                            put("expires_at", Instant.now().plusSeconds(3600).toString())
                            put("session_cookie", cookieB64)
                            put("cookie_expires_at", Instant.now().plusSeconds(86400).toString())
                        }.toString().encodeToByteArray()
                        val respFrame = hsCipher!!.encryptWithSeq(0L, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject { put("frame", b64Enc.encodeToString(respFrame)) }.toString()
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        assertFalse(pairingClient.hasSavedSessionCookie())
        val session = pairingClient.login(dummyContext).getOrThrow()
        assertEquals("sid-cookie-save", session.sid)
        assertTrue(pairingClient.hasSavedSessionCookie())
        assertTrue(rawCookie.contentEquals(vault.loadSessionCookie()))
        session.wipe()
    }

    @Test
    fun loginWithCookiePerforms3DhAndReturnsActiveSession() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cookie-login-1"
        val hostUrl = server.url("/").toString().trimEnd('/')
        val savedCookie = ByteArray(32) { (it + 33).toByte() }
        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
            storeSessionCookie(savedCookie)
        }
        val passkeyAuth = FakePasskeyAuthenticator()
        val pairingClient = PairingClient(http, vault, passkeyAuth) { it }

        var hsCipher: FrameCipher? = null
        var receivedCookieB64: String? = null

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/api/v1/auth/cookie/begin" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        assertEquals(deviceId, reqObj.getValue("device_id").jsonPrimitive.content)
                        val cEphPub = b64Dec.decode(reqObj.getValue("c_eph").jsonPrimitive.content)
                        val sEphKP = E2eeEngine.generateKeyPair()
                        val challenge = ByteArray(32) { 0x4B }
                        val serverDerived = deriveServerSessionKeys(
                            sStaticPriv = serverStaticKP.privateKey,
                            sEphPriv = sEphKP.privateKey,
                            cStaticPub = clientStaticKP.publicKey,
                            cEphPub = cEphPub,
                            challenge = challenge
                        )
                        hsCipher = FrameCipher(
                            sid = "hs-cookie-1",
                            sendKey = serverDerived.serverToClient,
                            recvKey = serverDerived.clientToServer,
                            sendDir = FrameCipher.DIR_S2C,
                            recvDir = FrameCipher.DIR_C2S
                        )
                        val tag = E2eeEngine.computeHandshakeTag(
                            tagKey = serverDerived.tagKey,
                            deviceId = deviceId,
                            cEphPub = cEphPub,
                            sEphPub = sEphKP.publicKey,
                            challenge = challenge
                        )
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject {
                                put("handshake_id", "hs-cookie-1")
                                put("s_eph", b64Enc.encodeToString(sEphKP.publicKey))
                                put("challenge", b64Enc.encodeToString(challenge))
                                put("handshake_tag", b64Enc.encodeToString(tag))
                            }.toString()
                        )
                    }
                    "/api/v1/auth/cookie/finish" -> {
                        val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                        assertEquals("hs-cookie-1", reqObj.getValue("handshake_id").jsonPrimitive.content)
                        val pt = hsCipher!!.decryptWithSeq(0L, b64Dec.decode(reqObj.getValue("frame").jsonPrimitive.content))
                        val ptObj = json.parseToJsonElement(pt.decodeToString()).jsonObject
                        receivedCookieB64 = ptObj.getValue("session_cookie").jsonPrimitive.content

                        val respPlain = buildJsonObject {
                            put("sid", "sid-from-cookie")
                            put("resume_token", "rt-from-cookie")
                            put("expires_at", Instant.now().plusSeconds(3600).toString())
                            put("cookie_expires_at", Instant.now().plusSeconds(86400).toString())
                        }.toString().encodeToByteArray()
                        val respFrame = hsCipher!!.encryptWithSeq(0L, respPlain)
                        MockResponse().setResponseCode(200).setBody(
                            buildJsonObject { put("frame", b64Enc.encodeToString(respFrame)) }.toString()
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        val session = pairingClient.loginWithCookie().getOrThrow()
        assertEquals("sid-from-cookie", session.sid)
        assertEquals("rt-from-cookie", session.resumeToken)
        assertEquals(b64Enc.encodeToString(savedCookie), receivedCookieB64)
        assertEquals(0, passkeyAuth.getPasskeyCalls)
        session.wipe()
    }

    @Test
    fun loginWithCookieRejectsTamperedHandshakeTag() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cookie-tamper"
        val hostUrl = server.url("/").toString().trimEnd('/')
        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
            storeSessionCookie(ByteArray(32) { 0x19 })
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }
        val sEphKP = E2eeEngine.generateKeyPair()

        server.enqueue(
            MockResponse().setResponseCode(200).setBody(
                buildJsonObject {
                    put("handshake_id", "hs-bad-tag")
                    put("s_eph", b64Enc.encodeToString(sEphKP.publicKey))
                    put("challenge", b64Enc.encodeToString(ByteArray(32) { 0x22 }))
                    put("handshake_tag", b64Enc.encodeToString(ByteArray(32) { 0x7F }))
                }.toString()
            )
        )

        val result = pairingClient.loginWithCookie()
        assertTrue(result.isFailure)
        assertTrue(result.exceptionOrNull() is HandshakeVerificationException)
        assertEquals(1, server.requestCount)
    }

    @Test
    fun loginWithCookieClearsCookieOnHttp401AndFailsWithCookieRejected() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-cookie-401"
        val hostUrl = server.url("/").toString().trimEnd('/')
        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
            storeSessionCookie(ByteArray(32) { 0x55 })
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        server.enqueue(MockResponse().setResponseCode(401).setBody("""{"error":"cookie expired"}"""))

        val res = pairingClient.loginWithCookie()
        assertTrue(res.isFailure)
        assertTrue(res.exceptionOrNull() is CookieRejectedException)
        assertNull(vault.loadSessionCookie())
        assertFalse(pairingClient.hasSavedSessionCookie())

        // Missing cookie after wipe -> CookieMissingException
        val missingRes = pairingClient.loginWithCookie()
        assertTrue(missingRes.isFailure)
        assertTrue(missingRes.exceptionOrNull() is CookieMissingException)
    }

    @Test
    fun logoutRevokeCookieFlagControlsLocalAndServerCookieRevocation() = runBlocking {
        val serverStaticKP = E2eeEngine.generateKeyPair()
        val clientStaticKP = E2eeEngine.generateKeyPair()
        val deviceId = "dev-logout-cookie"
        val hostUrl = server.url("/").toString().trimEnd('/')
        val vault = FakeIdentityVault().apply {
            storePairingIdentity(clientStaticKP.privateKey, serverStaticKP.publicKey, deviceId, hostUrl)
            storeSessionCookie(ByteArray(32) { 0x66 })
        }
        val pairingClient = PairingClient(http, vault, FakePasskeyAuthenticator()) { it }

        val revokeFlags = CopyOnWriteArrayList<Boolean?>()
        val serverKeys = deriveServerSessionKeys(
            sStaticPriv = serverStaticKP.privateKey,
            sEphPriv = serverStaticKP.privateKey,
            cStaticPub = clientStaticKP.publicKey,
            cEphPub = clientStaticKP.publicKey,
            challenge = ByteArray(32) { 0x11 }
        )
        val clientKeys1 = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = clientStaticKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = serverStaticKP.publicKey,
            challenge = ByteArray(32) { 0x11 }
        )
        val clientKeys2 = E2eeEngine.deriveClientSession(
            cStaticPriv = clientStaticKP.privateKey,
            cEphPriv = clientStaticKP.privateKey,
            sStaticPub = serverStaticKP.publicKey,
            sEphPub = serverStaticKP.publicKey,
            challenge = ByteArray(32) { 0x11 }
        )

        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                if (request.path == "/api/v1/auth/logout") {
                    val reqObj = json.parseToJsonElement(request.body.readUtf8()).jsonObject
                    val sid = reqObj.getValue("sid").jsonPrimitive.content
                    val frameBytes = b64Dec.decode(reqObj.getValue("frame").jsonPrimitive.content)
                    val logoutKey = E2eeEngine.deriveSubkey(serverKeys.clientToServer, "agyremote-v1-logout:$sid")
                    val logoutCipher = FrameCipher(
                        sid = "logout:$sid",
                        sendKey = ByteArray(32),
                        recvKey = logoutKey,
                        sendDir = FrameCipher.DIR_S2C,
                        recvDir = FrameCipher.DIR_C2S
                    )
                    val pt = json.parseToJsonElement(logoutCipher.decryptWithSeq(0L, frameBytes).decodeToString()).jsonObject
                    revokeFlags.add(pt["revoke_cookie"]?.jsonPrimitive?.booleanOrNull)
                    return MockResponse().setResponseCode(200).setBody("""{"ok":true}""")
                }
                return MockResponse().setResponseCode(404)
            }
        }

        val sessionPreserve = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = "sid-preserve",
            resumeToken = "rt-1",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys1,
            wsCipher = FrameCipher("sid-preserve", clientKeys1.clientToServer, clientKeys1.serverToClient)
        )
        pairingClient.logout(sessionPreserve, revokeCookie = false)
        assertNotNull("revokeCookie=false must preserve local cookie", vault.loadSessionCookie())

        val sessionRevoke = ActiveClientSession(
            host = hostUrl,
            deviceId = deviceId,
            sid = "sid-revoke",
            resumeToken = "rt-2",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = clientKeys2,
            wsCipher = FrameCipher("sid-revoke", clientKeys2.clientToServer, clientKeys2.serverToClient)
        )
        pairingClient.logout(sessionRevoke, revokeCookie = true)
        assertNull("revokeCookie=true must wipe local cookie", vault.loadSessionCookie())
        assertEquals(listOf(false, true), revokeFlags.toList())
    }

    @Test
    fun sessionControllerWithAutoLockOffDoesNotLockWhenBackgrounded() = runBlocking {
        val dummyVault = FakeIdentityVault()
        val pairingClient = PairingClient(http, dummyVault, FakePasskeyAuthenticator()) { it }
        val serverKeys = E2eeEngine.generateKeyPair()
        val clientKeys = E2eeEngine.generateKeyPair()
        val derived = E2eeEngine.deriveClientSession(
            cStaticPriv = clientKeys.privateKey,
            cEphPriv = clientKeys.privateKey,
            sStaticPub = serverKeys.publicKey,
            sEphPub = serverKeys.publicKey,
            challenge = ByteArray(32) { 0x77 }
        )
        val sid = "sid-autolock-off"
        val session = ActiveClientSession(
            host = server.url("/").toString().trimEnd('/'),
            deviceId = "dev-autolock",
            sid = sid,
            resumeToken = "rt-autolock",
            expiresAt = Instant.now().plusSeconds(3600),
            rootKeys = derived,
            wsCipher = FrameCipher(sid, derived.clientToServer, derived.serverToClient)
        )
        val wsClient = E2eeWebSocketClient(http, pairingClient, scope) { req, listener ->
            object : WebSocket {
                override fun request(): okhttp3.Request = req
                override fun queueSize(): Long = 0L
                override fun send(text: String): Boolean = false
                override fun send(bytes: ByteString): Boolean = true
                override fun close(code: Int, reason: String?): Boolean = true
                override fun cancel() = Unit
            }.also { ws ->
                val resp = Response.Builder()
                    .request(req)
                    .protocol(okhttp3.Protocol.HTTP_1_1)
                    .code(101)
                    .message("Switching Protocols")
                    .build()
                listener.onOpen(ws, resp)
            }
        }
        val fg = FakeForegroundServiceController()
        val controller = SessionController(pairingClient, wsClient, fg, scope)
        assertEquals(SessionController.AUTO_LOCK_OFF, SessionController.DEFAULT_AUTO_LOCK_MINUTES)

        controller.setAutoLockMinutes(SessionController.AUTO_LOCK_OFF)
        controller.onLoginSuccess(session)
        assertFalse(controller.uiLocked.value)

        controller.onAppBackgrounded()
        delay(100)
        assertFalse("AUTO_LOCK_OFF must never lock on background", controller.uiLocked.value)

        wsClient.disconnect()
    }

    private fun deriveServerSessionKeys(
        sStaticPriv: ByteArray,
        sEphPriv: ByteArray,
        cStaticPub: ByteArray,
        cEphPub: ByteArray,
        challenge: ByteArray
    ): app.agyremote.android.crypto.SessionKeys {
        // E2eeEngine.deriveClientSession computes:
        // dh1 = X25519(cEphPriv, sStaticPub)
        // dh2 = X25519(cStaticPriv, sEphPub)
        // dh3 = X25519(cEphPriv, sEphPub)
        // On server side:
        // dh1 = X25519(sStaticPriv, cEphPub)
        // dh2 = X25519(sEphPriv, cStaticPub)
        // dh3 = X25519(sEphPriv, cEphPub)
        // Passing (cStaticPriv=sEphPriv, cEphPriv=sStaticPriv, sStaticPub=cEphPub, sEphPub=cStaticPub)
        // yields:
        // dh1' = X25519(sStaticPriv, cEphPub) == dh1
        // dh2' = X25519(sEphPriv, cStaticPub) == dh2
        // Wait: dh3' = X25519(sStaticPriv, cStaticPub) != dh3!
        // So let's compute X25519 directly via java.security for server test helper!
        val dh1 = x25519(sStaticPriv, cEphPub)
        val dh2 = x25519(sEphPriv, cStaticPub)
        val dh3 = x25519(sEphPriv, cEphPub)
        val ikm = dh1 + dh2 + dh3
        val macExtract = javax.crypto.Mac.getInstance("HmacSHA256").apply {
            init(javax.crypto.spec.SecretKeySpec(challenge, "HmacSHA256"))
        }
        val prk = macExtract.doFinal(ikm)
        fun expand(info: String): ByteArray {
            val mac = javax.crypto.Mac.getInstance("HmacSHA256").apply {
                init(javax.crypto.spec.SecretKeySpec(prk, "HmacSHA256"))
            }
            mac.update(info.encodeToByteArray())
            mac.update(1.toByte())
            return mac.doFinal().copyOf(32)
        }
        return app.agyremote.android.crypto.SessionKeys(
            clientToServer = expand("agyremote-v1-c2s"),
            serverToClient = expand("agyremote-v1-s2c"),
            tagKey = expand("agyremote-v1-tag")
        )
    }

    private fun x25519(priv: ByteArray, pub: ByteArray): ByteArray {
        val spkiPrefix = byteArrayOf(0x30, 0x2A, 0x30, 0x05, 0x06, 0x03, 0x2B, 0x65, 0x6E, 0x03, 0x21, 0x00)
        val pkcs8Prefix = byteArrayOf(
            0x30, 0x2E, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06,
            0x03, 0x2B, 0x65, 0x6E, 0x04, 0x22, 0x04, 0x20
        )
        val kf = java.security.KeyFactory.getInstance("X25519")
        val privKey = kf.generatePrivate(java.security.spec.PKCS8EncodedKeySpec(pkcs8Prefix + priv))
        val pubKey = kf.generatePublic(java.security.spec.X509EncodedKeySpec(spkiPrefix + pub))
        val ka = javax.crypto.KeyAgreement.getInstance("X25519")
        ka.init(privKey)
        ka.doPhase(pubKey, true)
        return ka.generateSecret()
    }
}
