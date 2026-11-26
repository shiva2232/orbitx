import 'dart:async';

import 'package:flutter/cupertino.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:webview_flutter/webview_flutter.dart';

class WebView extends StatefulWidget {
  const WebView({super.key});

  @override
  State<WebView> createState() => _WebViewState();
}

class _WebViewState extends State<WebView> {
  late final WebViewController controller;

  static final _stylesheetTag = RegExp(
    r"""<link\b(?=[^>]*\brel=["']stylesheet["'])[^>]*>""",
    caseSensitive: false,
  );
  static final _scriptTag = RegExp(
    r"""<script\b(?=[^>]*\bsrc=["'][^"']+["'])[^>]*>[\s\S]*?</script\s*>""",
    caseSensitive: false,
  );
  static final _resourcePath = RegExp(
    r"""(?:src|href)=["']([^"']+)["']""",
    caseSensitive: false,
  );
  static final _faviconTag = RegExp(
    r"""<link\b(?=[^>]*\brel=["']icon["'])[^>]*>""",
    caseSensitive: false,
  );

  @override
  void initState() {
    super.initState();
    controller = WebViewController()
      ..setJavaScriptMode(JavaScriptMode.unrestricted)
      ..setNavigationDelegate(
        NavigationDelegate(
          onProgress: (int progress) {
            // Update loading bar.
          },
          onPageStarted: (String url) {},
          onPageFinished: (String url) {},
          onHttpError: (HttpResponseError error) {},
          onWebResourceError: (WebResourceError error) {},
          onNavigationRequest: (NavigationRequest request) {
            if (request.url.startsWith('https://www.youtube.com/')) {
              return NavigationDecision.prevent;
            }
            return NavigationDecision.navigate;
          },
        ),
      );
    unawaited(_loadLocalPage());
  }

  Future<void> _loadLocalPage() async {
    var html = await rootBundle.loadString('assets/dist/index.html');
    html = await _inlineResource(
      html,
      _stylesheetTag,
      (css) =>
          '<style>${css.replaceAll(RegExp(r'</style', caseSensitive: false), r'<\/style')}</style>',
    );
    html = await _inlineResource(
      html,
      _scriptTag,
      (script) =>
          '<script type="module">${script.replaceAll(RegExp(r'</script', caseSensitive: false), r'<\/script')}</script>',
    );
    html = html.replaceAll(_faviconTag, '');
    await controller.loadHtmlString(html);
  }

  Future<String> _inlineResource(
    String html,
    RegExp tagPattern,
    String Function(String content) makeInlineTag,
  ) async {
    final match = tagPattern.firstMatch(html);
    if (match == null) {
      throw StateError('Could not find a local page resource tag.');
    }

    final tag = match.group(0)!;
    final resourcePath = _resourcePath.firstMatch(tag)?.group(1);
    if (resourcePath == null) {
      throw StateError('Could not read the local page resource path.');
    }

    final uri = Uri.parse(resourcePath);
    final path = uri.path
        .replaceFirst(RegExp(r'^/'), '')
        .replaceFirst(RegExp(r'^\./'), '');
    if (uri.hasScheme ||
        uri.hasAuthority ||
        path.isEmpty ||
        path.split('/').contains('..')) {
      throw FormatException('Expected a local dist resource.', resourcePath);
    }

    final content = await rootBundle.loadString('assets/dist/$path');
    return html.replaceRange(match.start, match.end, makeInlineTag(content));
  }

  @override
  Widget build(BuildContext context) {
    return SizedBox.expand(
      child: WebViewWidget(
        controller: controller,
        gestureRecognizers: {
          Factory<VerticalDragGestureRecognizer>(
            () => VerticalDragGestureRecognizer(),
          ),
        },
      ),
    );
  }
}
