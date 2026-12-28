package persona.spacepro.remote

import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URI
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ExecutorService
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.SynchronousQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import javax.net.ssl.SNIHostName
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.X509TrustManager

/**
 * Loopback-only HTTP/1.1 reverse proxy that terminates the WebView's plaintext connection and
 * opens an SPKI-pinned TLS connection to a self-signed Hub. The WebView therefore never sees the
 * untrusted certificate while the Hub remains reachable over the LAN.
 */
internal class PinnedHubLoopbackProxy private constructor(
    val localBaseUrl: String,
    private val upstreamHost: String,
    private val upstreamPort: Int,
    private val expectedFingerprint: String,
    private val serverSocket: ServerSocket,
) : AutoCloseable {
    private val executor: ExecutorService = ThreadPoolExecutor(
        0,
        Int.MAX_VALUE,
        1,
        TimeUnit.SECONDS,
        SynchronousQueue(),
    ) { runnable ->
        Thread(runnable, "pinned-hub-loopback-proxy").apply { isDaemon = true }
    }
    private val activeSockets = ConcurrentHashMap.newKeySet<Socket>()
    @Volatile private var closed = false

    init {
        executor.execute(::acceptLoop)
    }

    private fun acceptLoop() {
        while (!closed) {
            val client = try {
                serverSocket.accept()
            } catch (_: IOException) {
                if (closed) return
                continue
            }
            if (closed) {
                closeQuietly(client)
                return
            }
            try {
                executor.execute { handleClient(client) }
            } catch (_: RejectedExecutionException) {
                closeQuietly(client)
                return
            }
        }
    }

    private fun handleClient(client: Socket) {
        activeSockets.add(client)
        if (closed) {
            closePair(client, null)
            return
        }
        var upstream: SSLSocket? = null
        try {
            client.tcpNoDelay = true
            upstream = connectUpstream()
            activeSockets.add(upstream)
            if (closed) {
                closePair(client, upstream)
                return
            }
            val clientInput = client.getInputStream()
            val clientOutput = client.getOutputStream()
            val upstreamInput = upstream.getInputStream()
            val upstreamOutput = upstream.getOutputStream()
            val first = Thread.currentThread()
            val second = Thread {
                pump(upstreamInput, clientOutput) { closePair(client, upstream) }
            }
            first.name = "pinned-hub-local-to-upstream"
            second.name = "pinned-hub-upstream-to-local"
            second.isDaemon = true
            second.start()
            pump(clientInput, upstreamOutput) { closePair(client, upstream) }
            second.join()
        } catch (_: Exception) {
            // A failed pin handshake or peer disconnect must not leave either side open.
        } finally {
            closePair(client, upstream)
        }
    }

    private fun connectUpstream(): SSLSocket {
        val trustManager = object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<X509Certificate>?, authType: String?) {
                throw CertificateException("Client certificates are not supported")
            }

            override fun checkServerTrusted(chain: Array<X509Certificate>?, authType: String?) {
                val leaf = chain?.firstOrNull()
                    ?: throw CertificateException("Missing server certificate")
                if (!HubTlsPin.matchesSpki(leaf.publicKey.encoded, expectedFingerprint)) {
                    throw CertificateException("Server SPKI fingerprint mismatch")
                }
            }

            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
        }
        val context = SSLContext.getInstance("TLS")
        context.init(null, arrayOf(trustManager), null)
        val socket = context.socketFactory.createSocket() as SSLSocket
        try {
            socket.tcpNoDelay = true
            val parameters = socket.sslParameters
            parameters.applicationProtocols = arrayOf("http/1.1")
            if (!isIpLiteral(upstreamHost)) {
                parameters.serverNames = listOf(SNIHostName(upstreamHost))
            }
            socket.sslParameters = parameters
            socket.connect(InetSocketAddress(upstreamHost, upstreamPort), CONNECT_TIMEOUT_MS)
            socket.soTimeout = CONNECT_TIMEOUT_MS
            socket.startHandshake()
            val peerCertificate = socket.session.peerCertificates.firstOrNull() as? X509Certificate
                ?: throw CertificateException("Missing peer certificate after handshake")
            if (!HubTlsPin.matchesSpki(peerCertificate.publicKey.encoded, expectedFingerprint)) {
                throw CertificateException("Peer SPKI fingerprint mismatch after handshake")
            }
            socket.soTimeout = READ_TIMEOUT_MS
            socket.tcpNoDelay = true
            return socket
        } catch (failure: Exception) {
            closeQuietly(socket)
            throw failure
        }
    }

    private fun pump(input: InputStream, output: OutputStream, onDone: () -> Unit) {
        try {
            val buffer = ByteArray(CHUNK_SIZE)
            while (true) {
                val count = input.read(buffer)
                if (count == -1) break
                output.write(buffer, 0, count)
                output.flush()
            }
        } catch (_: IOException) {
            // Peer disconnects are normal during WebSocket/HTTP teardown.
        } finally {
            onDone()
        }
    }

    private fun closePair(client: Socket, upstream: Socket?) {
        closeQuietly(client)
        upstream?.let(::closeQuietly)
        activeSockets.remove(client)
        upstream?.let(activeSockets::remove)
    }

    override fun close() {
        if (closed) return
        closed = true
        closeQuietly(serverSocket)
        activeSockets.toList().forEach(::closeQuietly)
        executor.shutdownNow()
    }

    private fun closeQuietly(closeable: AutoCloseable) {
        try {
            closeable.close()
        } catch (_: IOException) {
            // Closing during teardown can race with the peer; ignore.
        }
    }

    internal companion object {
        const val CONNECT_TIMEOUT_MS = 10_000
        const val READ_TIMEOUT_MS = 0
        const val CHUNK_SIZE = 16 * 1024

        fun isIpLiteral(host: String): Boolean =
            host.contains(':') || host.matches(Regex("""\d{1,3}(\.\d{1,3}){3}"""))

        fun create(hubUrl: String, expectedFingerprint: String): PinnedHubLoopbackProxy {
            val uri = URI(hubUrl.trim())
            require(uri.scheme?.equals("https", ignoreCase = true) == true) { "Pinned proxy requires HTTPS" }
            val host = uri.host?.takeIf(String::isNotBlank) ?: throw IllegalArgumentException("Missing hub host")
            val port = if (uri.port > 0) uri.port else 443
            val path = uri.rawPath.orEmpty().trimEnd('/').ifEmpty { "" }
            val serverSocket = ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"))
            val baseUrl = "http://127.0.0.1:${serverSocket.localPort}$path"
            return PinnedHubLoopbackProxy(
                localBaseUrl = baseUrl,
                upstreamHost = host,
                upstreamPort = port,
                expectedFingerprint = expectedFingerprint.trim(),
                serverSocket = serverSocket,
            )
        }
    }
}
