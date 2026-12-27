#if os(iOS)
import AuthenticationServices
import UIKit
import WebKit

/// Presents the Feishu browser-OAuth authorization page inside Persona and stops at the hub's `/lark-oauth`
/// return address, so the code and state go to the authenticated hub client without a separate Persona Web
/// sign-in in Safari. The host is the hub itself, which is why this uses an in-app web view rather than
/// `ASWebAuthenticationSession`'s HTTPS callback: that callback requires the hub host to be registered in the
/// app's `webcredentials` associated domains, which a self-hosted hub cannot be.
///
/// Mirrors `LarkOAuthWebView` in `LarkSyncSection.swift`: the navigation to `/lark-oauth` never loads, the
/// delegate hands the URL back, and the model exchanges `code`/`state` through the existing authenticated route.
@MainActor
final class LarkCalendarOAuthBrowser: UIViewController, WKNavigationDelegate, UIAdaptivePresentationControllerDelegate {
    private let url: URL
    private let redirect: String
    private var completion: ((Result<URL, Error>) -> Void)?
    private var webView: WKWebView!
    private var resolved = false
    /// Keeps the controller (and its web view) alive until the presentation finishes; the controller holds its
    /// delegate weakly.
    private var keepAlive: LarkCalendarOAuthBrowser?

    static func run(url: URL, redirect: String) async throws -> URL {
        guard let presenter = Foreground.topController() else { throw CancellationError() }
        return try await withCheckedThrowingContinuation { continuation in
            let browser = LarkCalendarOAuthBrowser(url: url, redirect: redirect) { result in
                continuation.resume(with: result)
            }
            browser.keepAlive = browser
            let navigation = UINavigationController(rootViewController: browser)
            navigation.modalPresentationStyle = .pageSheet
            navigation.presentationController?.delegate = browser
            navigation.sheetPresentationController?.detents = [.large()]
            presenter.present(navigation, animated: true)
        }
    }

    private init(url: URL, redirect: String, completion: @escaping (Result<URL, Error>) -> Void) {
        self.url = url
        self.redirect = redirect
        self.completion = completion
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not supported") }

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .systemBackground

        let webView = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        webView.navigationDelegate = self
        webView.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(webView)
        NSLayoutConstraint.activate([
            webView.topAnchor.constraint(equalTo: view.topAnchor),
            webView.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            webView.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            webView.bottomAnchor.constraint(equalTo: view.bottomAnchor),
        ])
        self.webView = webView

        navigationItem.title = String(localized: "Lark")
        navigationItem.leftBarButtonItem = UIBarButtonItem(
            barButtonSystemItem: .close, target: self, action: #selector(closeTapped)
        )
        webView.load(URLRequest(url: url))
    }

    @objc private func closeTapped() {
        finish(.failure(ASWebAuthenticationSessionError(.canceledLogin)))
    }

    // Swipe-to-dismiss (the sheet's interactive dismissal) also ends the session as a cancellation.
    func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
        guard !resolved else { return }
        resolved = true
        completion?(.failure(ASWebAuthenticationSessionError(.canceledLogin)))
        completion = nil
        keepAlive = nil
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void) {
        guard let callbackURL = navigationAction.request.url,
              LarkOAuthReturn.parse(callbackURL, redirect: redirect) != nil else {
            decisionHandler(.allow)
            return
        }
        decisionHandler(.cancel)
        finish(.success(callbackURL))
    }

    private func finish(_ result: Result<URL, Error>) {
        guard !resolved else { return }
        resolved = true
        navigationController?.dismiss(animated: true) { [weak self] in
            guard let self else { return }
            self.completion?(result)
            self.completion = nil
            self.keepAlive = nil
        }
    }
}
#endif
