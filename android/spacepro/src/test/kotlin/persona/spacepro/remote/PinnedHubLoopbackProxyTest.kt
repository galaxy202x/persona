package persona.spacepro.remote

import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.File
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.security.KeyStore
import java.security.MessageDigest
import java.security.cert.X509Certificate
import java.util.Base64
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket
import javax.net.ssl.TrustManagerFactory

private fun closeQuietly(closeable: AutoCloseable) {
    try {
        closeable.close()
    } catch (_: Exception) {
        // Best-effort test teardown.
    }
}

private fun readFully(input: InputStream, buffer: ByteArray) {
    var offset = 0
    while (offset < buffer.size) {
        val count = input.read(buffer, offset, buffer.size - offset)
        if (count == -1) throw AssertionError("Connection closed before frame completed")
        offset += count
    }
}

class PinnedHubLoopbackProxyTest {
    private val tempDir = Files.createTempDirectory("pico-pinned-proxy-").toFile()
    private val servers = mutableListOf<TestHubServer>()
    private val proxies = mutableListOf<PinnedHubLoopbackProxy>()

    @After
    fun tearDown() {
        proxies.toList().forEach(::closeQuietly)
        servers.toList().forEach(::closeQuietly)
        tempDir.deleteRecursively()
    }

    @Test
    fun matchingSpkiProxiesHttp11UpgradeAndBothDirectionsOfWebSocketFrames() {
        val hub = TestHubServer.start(tempDir, "hub-match")
        servers += hub
        val pin = hub.spkiPin()
        val proxy = PinnedHubLoopbackProxy.create("https://127.0.0.1:${hub.port}/hub", pin)
        proxies += proxy

        assertEquals("http://127.0.0.1:${proxy.localPort()}/hub", proxy.localBaseUrl)
        Socket("127.0.0.1", proxy.localPort()).use { client ->
            client.tcpNoDelay = true
            val request = buildString {
                append("GET /hub/api/v1/ws HTTP/1.1\r\n")
                append("Host: 127.0.0.1:${proxy.localPort()}\r\n")
                append("Upgrade: websocket\r\n")
                append("Connection: Upgrade\r\n")
                append("Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
                append("Sec-WebSocket-Version: 13\r\n\r\n")
            }.toByteArray(StandardCharsets.UTF_8)
            client.getOutputStream().write(request)
            client.getOutputStream().flush()
            client.getOutputStream().write("CLIENT-FRAME".toByteArray(StandardCharsets.UTF_8))
            client.getOutputStream().flush()

            val response = readUntilHeaders(client.getInputStream())
            val headerText = response.toString(StandardCharsets.UTF_8)
            assertTrue(headerText.startsWith("HTTP/1.1 101"))
            assertTrue(headerText.contains("Upgrade: websocket", ignoreCase = true))

            val serverFrame = ByteArray(12)
            readFully(client.getInputStream(), serverFrame)
            assertEquals("SERVER-FRAME", String(serverFrame, StandardCharsets.UTF_8))
        }

        assertTrue(hub.requestLatch.await(5, TimeUnit.SECONDS))
        assertEquals("http/1.1", hub.negotiatedApplicationProtocol)
        assertArrayEquals(
            "GET /hub/api/v1/ws HTTP/1.1".toByteArray(StandardCharsets.UTF_8),
            hub.requestLineBytes,
        )
        assertArrayEquals(
            "CLIENT-FRAME".toByteArray(StandardCharsets.UTF_8),
            hub.clientFrameBytes,
        )
    }

    @Test
    fun wrongSpkiRejectsBeforeRequestBytesAreForwarded() {
        val hub = TestHubServer.start(tempDir, "hub-wrong")
        servers += hub
        val wrongPin = Base64.getUrlEncoder().withoutPadding()
            .encodeToString(ByteArray(32) { it.toByte() })
        val proxy = PinnedHubLoopbackProxy.create("https://127.0.0.1:${hub.port}", wrongPin)
        proxies += proxy

        Socket("127.0.0.1", proxy.localPort()).use { client ->
            client.soTimeout = 3_000
            client.getOutputStream().write(
                "GET /api/v1/ws HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n".toByteArray(StandardCharsets.UTF_8),
            )
            client.getOutputStream().flush()
            val response = runCatching { client.getInputStream().read() }.getOrDefault(-1)
            assertEquals("TLS pin mismatch must close without an HTTP response", -1, response)
        }

        assertFalse(hub.requestLatch.await(500, TimeUnit.MILLISECONDS))
        assertEquals(0, hub.receivedBytes)
    }

    @Test
    fun closeReleasesLocalPortAndActiveSockets() {
        val hub = TestHubServer.start(tempDir, "hub-close")
        servers += hub
        val proxy = PinnedHubLoopbackProxy.create("https://127.0.0.1:${hub.port}", hub.spkiPin())
        proxies += proxy

        val client = Socket("127.0.0.1", proxy.localPort())
        client.tcpNoDelay = true
        client.soTimeout = 30_000
        client.getOutputStream().write(
            buildString {
                append("GET /hub/api/v1/ws HTTP/1.1\r\n")
                append("Host: 127.0.0.1:${proxy.localPort()}\r\n")
                append("Upgrade: websocket\r\n")
                append("Connection: Upgrade\r\n")
                append("Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
                append("Sec-WebSocket-Version: 13\r\n\r\n")
            }.toByteArray(StandardCharsets.UTF_8),
        )
        client.getOutputStream().flush()
        client.getOutputStream().write("CLIENT-FRAME".toByteArray(StandardCharsets.UTF_8))
        client.getOutputStream().flush()
        val response = readUntilHeaders(client.getInputStream())
        assertTrue(response.toString(StandardCharsets.UTF_8).startsWith("HTTP/1.1 101"))
        readFully(client.getInputStream(), ByteArray(12))
        val clientReadThread = Thread {
            try {
                client.getInputStream().read()
            } catch (_: Exception) {
                // Expected when proxy.close() terminates the active socket.
            }
        }.apply { isDaemon = true; start() }

        assertTrue(hub.requestLatch.await(5, TimeUnit.SECONDS))
        assertTrue("Active WebSocket must remain registered before proxy close", hub.activeClientClosed.count > 0)

        proxy.close()
        assertTrue(hub.activeClientClosed.await(5, TimeUnit.SECONDS))
        clientReadThread.join(5_000)
        client.close()
        assertFalse(hub.serverSocket.isClosed)
        assertFalse(canConnectToPort(proxy.localPort()))
    }

    private fun canConnectToPort(port: Int): Boolean = runCatching {
        Socket().use { it.connect(InetAddress.getByName("127.0.0.1").let { InetSocketAddress(it, port) }, 250) }
    }.isSuccess

    private fun readUntilHeaders(input: java.io.InputStream): ByteArrayOutputStream {
        val output = ByteArrayOutputStream()
        var previous = '\u0000'
        while (true) {
            val value = input.read()
            if (value == -1) throw AssertionError("Connection closed before response headers")
            output.write(value)
            val character = value.toChar()
            if (previous == '\r' && character == '\n') {
                val text = output.toString(StandardCharsets.UTF_8)
                if (text.endsWith("\r\n\r\n")) return output
            }
            previous = character
        }
    }

    private fun PinnedHubLoopbackProxy.localPort(): Int =
        localBaseUrl.substringAfterLast(':').substringBefore('/').toInt()

    private class TestHubServer private constructor(
        val port: Int,
        val serverSocket: SSLServerSocket,
        private val keyStore: KeyStore,
        private val keyPassword: CharArray,
    ) : AutoCloseable {
        val requestLatch = CountDownLatch(1)
        val activeClientClosed = CountDownLatch(1)
        @Volatile var negotiatedApplicationProtocol: String? = null
        @Volatile var requestLineBytes: ByteArray? = null
        @Volatile var clientFrameBytes: ByteArray? = null
        @Volatile var receivedBytes = 0
        private val serverThread = Thread(::acceptLoop, "test-hub-server").apply { isDaemon = true }
        @Volatile private var currentClient: SSLSocket? = null

        init {
            serverThread.start()
        }

        fun spkiPin(): String {
            val alias = keyStore.aliases().toList().singleOrNull()
                ?: throw IllegalStateException("Test keystore aliases: ${keyStore.aliases().toList()}")
            val certificate = keyStore.getCertificate(alias) as? X509Certificate
                ?: throw IllegalStateException("Missing X509 certificate for $alias")
            return Base64.getUrlEncoder().withoutPadding()
                .encodeToString(MessageDigest.getInstance("SHA-256").digest(certificate.publicKey.encoded))
        }

        private fun acceptLoop() {
            while (!serverSocket.isClosed) {
                val client = try {
                    serverSocket.accept() as SSLSocket
                } catch (_: Exception) {
                    return
                }
                currentClient = client
                Thread { handle(client) }.apply { isDaemon = true }.start()
            }
        }

        private fun handle(client: SSLSocket) {
            try {
                client.use { socket ->
                    socket.soTimeout = 5_000
                    socket.startHandshake()
                    negotiatedApplicationProtocol = socket.applicationProtocol
                    val input = socket.getInputStream()
                    val request = readHttpRequest(input)
                    requestLineBytes = request.lineBytes
                    receivedBytes = request.totalBytes
                    requestLatch.countDown()

                    if (request.path.startsWith("/hub/api/v1/ws")) {
                        val frame = ByteArray(12)
                        readFully(input, frame)
                        clientFrameBytes = frame
                        socket.getOutputStream().write(
                            "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"
                                .toByteArray(StandardCharsets.UTF_8),
                        )
                        socket.getOutputStream().flush()
                        socket.getOutputStream().write("SERVER-FRAME".toByteArray(StandardCharsets.UTF_8))
                        socket.getOutputStream().flush()
                        input.read()
                    } else {
                        val body = "ok".toByteArray()
                        socket.getOutputStream().write(
                            "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n".toByteArray(StandardCharsets.UTF_8) + body,
                        )
                        socket.getOutputStream().flush()
                    }
                }
            } catch (_: Exception) {
                // Expected when the proxy rejects a bad pin or closes during teardown.
            } finally {
                activeClientClosed.countDown()
            }
        }

        private data class Request(val lineBytes: ByteArray, val path: String, val totalBytes: Int)

        private fun readHttpRequest(input: InputStream): Request {
            var contentLength = 0
            var path = ""
            val headerBytes = ByteArrayOutputStream()
            var previous = '\u0000'
            while (true) {
                val value = input.read()
                if (value == -1) throw AssertionError("Hub closed before request headers")
                val character = value.toChar()
                headerBytes.write(value)
                if (previous == '\r' && character == '\n') {
                    val headerText = headerBytes.toString(StandardCharsets.UTF_8)
                    if (headerText.endsWith("\r\n\r\n")) break
                }
                previous = character
            }
            val headerText = headerBytes.toString(StandardCharsets.UTF_8)
            val requestLine = headerText.lineSequence().firstOrNull().orEmpty()
            headerText.lineSequence().forEach { raw ->
                if (raw.startsWith("GET ")) {
                    path = raw.split(' ').getOrNull(1).orEmpty()
                }
                if (raw.startsWith("Content-Length:", ignoreCase = true)) {
                    contentLength = raw.substringAfter(':').trim().toIntOrNull() ?: 0
                }
            }
            repeat(contentLength) { input.read() }
            return Request(requestLine.toByteArray(StandardCharsets.UTF_8), path, headerBytes.size() + contentLength)
        }

        override fun close() {
            currentClient?.let(::closeQuietly)
            closeQuietly(serverSocket)
        }

        companion object {
            fun start(directory: File, alias: String): TestHubServer {
                val keystoreFile = File(directory, "$alias.p12")
                val password = "changeit".toCharArray()
                generateKeyStore(keystoreFile, alias, password)
                val keyStore = KeyStore.getInstance("PKCS12").apply {
                    keystoreFile.inputStream().use { load(it, password) }
                }
                val keyManagerFactory = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm()).apply {
                    init(keyStore, password)
                }
                val trustManagerFactory = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm()).apply {
                    init(keyStore)
                }
                val context = SSLContext.getInstance("TLS").apply {
                    init(keyManagerFactory.keyManagers, trustManagerFactory.trustManagers, null)
                }
                val factory = context.serverSocketFactory
                val socket = factory.createServerSocket(
                    0,
                    50,
                    InetAddress.getByName("127.0.0.1"),
                ) as SSLServerSocket
                socket.needClientAuth = false
                val parameters = socket.sslParameters
                parameters.applicationProtocols = arrayOf("http/1.1")
                socket.sslParameters = parameters
                return TestHubServer(socket.localPort, socket, keyStore, password)
            }

            private fun generateKeyStore(file: File, alias: String, password: CharArray) {
                val keytool = File(System.getProperty("java.home"), "bin/keytool")
                val process = ProcessBuilder(
                    keytool.absolutePath,
                    "-genkeypair",
                    "-alias", alias,
                    "-keyalg", "RSA",
                    "-keysize", "2048",
                    "-sigalg", "SHA256withRSA",
                    "-validity", "1",
                    "-keystore", file.absolutePath,
                    "-storetype", "PKCS12",
                    "-storepass", String(password),
                    "-keypass", String(password),
                    "-dname", "CN=127.0.0.1",
                    "-ext", "SAN=IP:127.0.0.1",
                ).redirectErrorStream(true).start()
                val output = process.inputStream.readBytes().toString(StandardCharsets.UTF_8)
                if (!process.waitFor(30, TimeUnit.SECONDS) || process.exitValue() != 0) {
                    throw IllegalStateException("keytool failed: $output")
                }
            }
        }
    }
}
