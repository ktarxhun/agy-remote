package app.agyremote.android.net

import app.agyremote.android.auth.ActiveClientSession
import app.agyremote.android.auth.HttpStatusException
import app.agyremote.android.auth.PairingClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.toByteString
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

enum class ConnectionState {
    DISCONNECTED,
    CONNECTING,
    CONNECTED,
    RECONNECTING
}

class E2eeWebSocketClient(
    private val http: OkHttpClient,
    private val pairingClient: PairingClient,
    private val scope: CoroutineScope,
    private val rpcTimeoutMs: Long = 30_000L,
    private val webSocketFactory: (Request, WebSocketListener) -> WebSocket = { req, listener ->
        http.newWebSocket(req, listener)
    }
) {
    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    private val _connectionState = MutableStateFlow(ConnectionState.DISCONNECTED)
    val connectionState: StateFlow<ConnectionState> = _connectionState.asStateFlow()

    private val _events = MutableSharedFlow<RpcEvent>(extraBufferCapacity = 256)
    val events: SharedFlow<RpcEvent> = _events.asSharedFlow()

    private val _sessionInvalidated = MutableSharedFlow<Unit>(extraBufferCapacity = 8)
    val sessionInvalidated: SharedFlow<Unit> = _sessionInvalidated.asSharedFlow()

    @Volatile
    var onSessionInvalidated: (() -> Unit)? = null

    private data class BoundSocket(
        val ws: WebSocket,
        val session: ActiveClientSession,
        val gen: Long
    )

    private val stateMutex = Mutex()
    private val writeMutex = Mutex()
    private val socketRefLock = Any()
    private val reconnectLock = Any()
    private val socketGen = AtomicLong(0L)
    private val rpcCounter = AtomicLong(0L)
    private val pendingRpcs = ConcurrentHashMap<String, CompletableDeferred<Result<JsonElement>>>()
    private val lastEventIds = ConcurrentHashMap<String, Long>()
    private val manualDisconnect = AtomicBoolean(false)

    @Volatile
    var currentSession: ActiveClientSession? = null
        private set

    @Volatile
    private var boundSocket: BoundSocket? = null

    @Volatile
    private var reconnectJob: Job? = null

    fun trackThread(threadId: String, afterEventId: Long = 0L) {
        if (threadId.isBlank()) return
        lastEventIds.compute(threadId) { _, existing ->
            maxOf(existing ?: 0L, afterEventId)
        }
    }

    fun getLastEventId(threadId: String): Long = lastEventIds[threadId] ?: 0L

    suspend fun connect(session: ActiveClientSession) {
        val prevReconnect = synchronized(reconnectLock) {
            manualDisconnect.set(false)
            val prev = reconnectJob
            reconnectJob = null
            prev?.cancel()
            prev
        }
        prevReconnect?.join()
        stateMutex.withLock {
            writeMutex.withLock {
                manualDisconnect.set(false)
                currentSession = session
                _connectionState.value = ConnectionState.CONNECTING
                openSocketLocked(session, replayTrackedThreads = false)
            }
        }
    }

    suspend fun notifyNetworkChanged() {
        val sess = currentSession ?: return
        if (manualDisconnect.get() || sess.isExpired()) return
        triggerReconnect()
    }

    suspend fun rpc(method: String, params: JsonElement = JsonObject(emptyMap())): Result<JsonElement> {
        val id = "rpc-${rpcCounter.incrementAndGet()}"
        val deferred = CompletableDeferred<Result<JsonElement>>()
        pendingRpcs[id] = deferred

        val sent = sendEncryptedRpcRequest(id, method, params)
        if (!sent) {
            pendingRpcs.remove(id)
            return Result.failure(IOException("WebSocket bağlantısı etkin değil"))
        }

        return try {
            withTimeout(rpcTimeoutMs) {
                deferred.await()
            }
        } catch (ce: CancellationException) {
            pendingRpcs.remove(id)
            throw ce
        } catch (t: Throwable) {
            pendingRpcs.remove(id)
            Result.failure(t)
        }
    }

    suspend fun disconnect() {
        val jobToWait = synchronized(reconnectLock) {
            manualDisconnect.set(true)
            val prev = reconnectJob
            reconnectJob = null
            prev?.cancel()
            prev
        }
        jobToWait?.join()
        stateMutex.withLock {
            writeMutex.withLock {
                closeCurrentSocketLocked("client disconnect")
                failPendingRpcs(IOException("Bağlantı kapatıldı"))
                currentSession = null
                _connectionState.value = ConnectionState.DISCONNECTED
            }
        }
    }

    private suspend fun sendEncryptedRpcRequest(id: String, method: String, params: JsonElement): Boolean {
        val reqJson = json.encodeToString(
            RpcRequest.serializer(),
            RpcRequest(id = id, method = method, params = params)
        )
        return writeMutex.withLock {
            val bound = synchronized(socketRefLock) { boundSocket } ?: return@withLock false
            val encrypted = try {
                bound.session.wsCipher.encrypt(reqJson.encodeToByteArray())
            } catch (_: Throwable) {
                return@withLock false
            }
            bound.ws.send(encrypted.toByteString())
        }
    }

    private fun openSocketLocked(session: ActiveClientSession, replayTrackedThreads: Boolean) {
        closeCurrentSocketLocked("replacing socket")

        val gen = socketGen.incrementAndGet()
        val wsUrl = pairingClient.buildWsUrl(session.sid, session.host)
        val req = Request.Builder().url(wsUrl).build()

        val createdSocket = webSocketFactory(req, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                synchronized(socketRefLock) {
                    if (socketGen.get() != gen || manualDisconnect.get()) {
                        webSocket.close(1000, "stale")
                        return
                    }
                    if (boundSocket == null) {
                        boundSocket = BoundSocket(webSocket, session, gen)
                    }
                }
                _connectionState.value = ConnectionState.CONNECTED
                if (replayTrackedThreads) {
                    scope.launch {
                        replayTracked()
                    }
                }
            }

            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                val bound = synchronized(socketRefLock) {
                    boundSocket?.takeIf { it.gen == gen }
                } ?: return
                val plain = try {
                    bound.session.wsCipher.decrypt(bytes.toByteArray()).decodeToString()
                } catch (_: Throwable) {
                    handleSocketDrop(gen)
                    return
                }
                dispatchDecryptedMessage(plain)
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                if (socketGen.get() == gen) {
                    webSocket.close(code, reason)
                }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                handleSocketDrop(gen)
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                handleSocketDrop(gen)
            }
        })

        synchronized(socketRefLock) {
            if (socketGen.get() == gen && !manualDisconnect.get()) {
                boundSocket = BoundSocket(createdSocket, session, gen)
            } else {
                runCatching { createdSocket.close(1000, "stale") }
            }
        }
    }

    private fun closeCurrentSocketLocked(reason: String) {
        val existing = synchronized(socketRefLock) {
            socketGen.incrementAndGet()
            val prev = boundSocket
            boundSocket = null
            prev
        }
        if (existing != null) {
            runCatching { existing.ws.close(1000, reason) }
        }
    }

    private fun handleSocketDrop(droppedGen: Long) {
        synchronized(socketRefLock) {
            if (socketGen.get() != droppedGen) return
            boundSocket = null
        }
        if (manualDisconnect.get()) return
        failPendingRpcs(IOException("WebSocket bağlantısı kesildi"))
        triggerReconnect()
    }

    private fun triggerReconnect() {
        synchronized(reconnectLock) {
            if (manualDisconnect.get()) return
            val existing = reconnectJob
            if (existing != null && existing.isActive) return

            reconnectJob = scope.launch {
                var attempt = 0
                while (!manualDisconnect.get()) {
                    val sess = currentSession ?: break
                    if (sess.isExpired()) {
                        stateMutex.withLock {
                            writeMutex.withLock {
                                closeCurrentSocketLocked("session expired")
                                currentSession?.wipe()
                                currentSession = null
                                _connectionState.value = ConnectionState.DISCONNECTED
                            }
                        }
                        onSessionInvalidated?.invoke()
                        _sessionInvalidated.tryEmit(Unit)
                        break
                    }
                    _connectionState.value = ConnectionState.RECONNECTING

                    val resumed = pairingClient.resume(sess)
                    if (resumed.isSuccess) {
                        val newSess = resumed.getOrThrow()
                        stateMutex.withLock {
                            if (manualDisconnect.get()) {
                                newSess.wipe()
                                return@launch
                            }
                            writeMutex.withLock {
                                closeCurrentSocketLocked("replacing socket")
                                sess.wsCipher.wipe()
                                currentSession = newSess
                                _connectionState.value = ConnectionState.CONNECTING
                                openSocketLocked(newSess, replayTrackedThreads = true)
                            }
                        }
                        return@launch
                    }

                    val err = resumed.exceptionOrNull()
                    if (err is HttpStatusException && (err.code == 401 || err.code == 403)) {
                        stateMutex.withLock {
                            writeMutex.withLock {
                                closeCurrentSocketLocked("session rejected")
                                currentSession?.wipe()
                                currentSession = null
                                _connectionState.value = ConnectionState.DISCONNECTED
                            }
                        }
                        onSessionInvalidated?.invoke()
                        _sessionInvalidated.tryEmit(Unit)
                        return@launch
                    }

                    attempt++
                    val backoffMs = minOf(15_000L, 300L * (1L shl minOf(attempt, 5)))
                    delay(backoffMs)
                }
            }
        }
    }

    private suspend fun replayTracked() {
        val threads = lastEventIds.entries.map { it.key to it.value }
        for ((threadId, afterEventId) in threads) {
            val params = json.encodeToJsonElement(
                ReplayParams(threadId = threadId, afterEventId = afterEventId)
            )
            val result = rpc(RpcMethod.REPLAY, params)
            result.onSuccess { elem ->
                val replayResp = runCatching {
                    json.decodeFromJsonElement(ReplayResult.serializer(), elem)
                }.getOrNull() ?: return@onSuccess
                for (ev in replayResp.events) {
                    recordEventId(ev)
                    _events.tryEmit(RpcEvent.Acp(ev))
                }
            }
        }
    }

    private fun dispatchDecryptedMessage(plain: String) {
        val root = runCatching { json.parseToJsonElement(plain).jsonObject }.getOrNull() ?: return
        val type = root["type"]?.jsonPrimitive?.content ?: return

        when (type) {
            "response" -> {
                val resp = runCatching {
                    json.decodeFromJsonElement(RpcResponse.serializer(), root)
                }.getOrNull() ?: return
                val waiter = pendingRpcs.remove(resp.id) ?: return
                if (resp.error != null) {
                    waiter.complete(Result.failure(RpcCallException(resp.error.code, resp.error.message)))
                } else {
                    waiter.complete(Result.success(resp.result ?: JsonObject(emptyMap())))
                }
            }
            "event" -> {
                val env = runCatching {
                    json.decodeFromJsonElement(PushEventEnvelope.serializer(), root)
                }.getOrNull() ?: return
                val mapped = when (env.name) {
                    "acp.event" -> {
                        val ev = runCatching {
                            json.decodeFromJsonElement(SessionEvent.serializer(), env.event)
                        }.getOrNull() ?: return
                        recordEventId(ev)
                        RpcEvent.Acp(ev)
                    }
                    "desktop.update" -> {
                        val upd = runCatching {
                            json.decodeFromJsonElement(DesktopUpdateEvent.serializer(), env.event)
                        }.getOrNull() ?: return
                        RpcEvent.DesktopUpdate(upd)
                    }
                    "swap.updated" -> {
                        val snap = runCatching {
                            json.decodeFromJsonElement(SwapSnapshot.serializer(), env.event)
                        }.getOrNull() ?: return
                        RpcEvent.SwapUpdated(snap)
                    }
                    else -> RpcEvent.Unknown(env.name, env.event)
                }
                _events.tryEmit(mapped)
            }
        }
    }

    private fun recordEventId(ev: SessionEvent) {
        if (ev.threadId.isBlank()) return
        lastEventIds.compute(ev.threadId) { _, prev ->
            maxOf(prev ?: 0L, ev.eventId)
        }
    }

    private fun failPendingRpcs(cause: Throwable) {
        val keys = pendingRpcs.keys.toList()
        for (k in keys) {
            pendingRpcs.remove(k)?.complete(Result.failure(cause))
        }
    }
}
