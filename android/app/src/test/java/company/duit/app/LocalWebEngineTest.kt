package company.duit.app

import company.duit.app.engine.LocalWebEngine
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class LocalWebEngineTest {
    @Test
    fun extractReadableSummary_stripsScriptsNavAndDecodesEntities() {
        val html = """
            <html>
              <head><title>DUIT &amp; Test</title><style>.hidden{display:none}</style></head>
              <body>
                <nav><a href="/home">Home</a><a href="/pricing">Pricing</a></nav>
                <script>console.log("tracking");</script>
                <main><h1>Hello World</h1><p>Read &quot;clean&quot; text.</p></main>
                <footer>Copyright 2026</footer>
              </body>
            </html>
        """.trimIndent()

        val summary = LocalWebEngine.extractReadableSummary("https://example.com", html)
        assertEquals("DUIT & Test", summary.title)
        assertTrue(summary.excerpt.contains("Hello World"))
        assertTrue(summary.excerpt.contains("Read \"clean\" text."))
        assertFalse(summary.excerpt.contains("tracking"))
        assertFalse(summary.excerpt.contains("Pricing"))
        assertFalse(summary.excerpt.contains("Copyright"))
    }

    @Test(expected = IllegalArgumentException::class)
    fun normalizePublicUrl_rejectsFileScheme() {
        LocalWebEngine.normalizePublicUrl("file:///etc/passwd")
    }
}
