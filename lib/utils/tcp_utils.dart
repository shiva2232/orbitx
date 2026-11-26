import 'dart:convert';
import 'dart:io';

import 'package:orbitx/models/proxies_model.dart';

Future<ProxyResponse> getTcpProxies(String addr, {int port = 7500}) async {
  final uri = Uri(
    scheme: 'http',
    host: addr,
    port: port,
    path: '/api/proxy/tcp',
  );
  final client = HttpClient()..connectionTimeout = const Duration(seconds: 5);

  try {
    final auth = base64.encode(utf8.encode("admin:password"));
    final request = await client.getUrl(uri);
    request.persistentConnection = false;
    request.headers.set(HttpHeaders.authorizationHeader, 'Basic $auth');
    final response = await request.close().timeout(const Duration(seconds: 5));
    final body = await utf8.decoder
        .bind(response)
        .join()
        .timeout(const Duration(seconds: 5));
    if (response.statusCode != HttpStatus.ok) {
      throw HttpException(
        'FRPS API returned HTTP ${response.statusCode}: $body',
        uri: uri,
      );
    }

    final decoded = jsonDecode(body);
    if (decoded is! Map<String, dynamic>) {
      throw const FormatException('FRPS API response was not a JSON object');
    }
    return ProxyResponse.fromJson(decoded);
  } finally {
    client.close(force: true);
  }
}
