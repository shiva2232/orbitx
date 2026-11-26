import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:orbitx/utils/tcp_utils.dart';

void main() {
  test('getTcpProxies requests the FRPS TCP proxy endpoint', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    final requests = server.listen((request) async {
      expect(request.method, 'GET');
      expect(request.uri.path, '/api/proxy/tcp');
      expect(
        request.headers.value(HttpHeaders.authorizationHeader),
        'Basic ${base64.encode(utf8.encode('admin:password'))}',
      );
      request.response.write(jsonEncode({'proxies': []}));
      await request.response.close();
    });
    addTearDown(() async {
      await requests.cancel();
      await server.close(force: true);
    });

    final response = await getTcpProxies('127.0.0.1', port: server.port);

    expect(response.proxies, isEmpty);
  });

  test('getTcpProxies reports unsuccessful FRPS API responses', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    final requests = server.listen((request) async {
      request.response.statusCode = HttpStatus.serviceUnavailable;
      request.response.write('FRPS is starting');
      await request.response.close();
    });
    addTearDown(() async {
      await requests.cancel();
      await server.close(force: true);
    });

    await expectLater(
      getTcpProxies('127.0.0.1', port: server.port),
      throwsA(isA<HttpException>()),
    );
  });
}
