import 'package:flutter_test/flutter_test.dart';
import 'package:orbitx/helper/frp_config.dart';

void main() {
  test('FrpcConfig retries after a failed server login', () {
    final config = FrpcConfig(
      serverAddr: '10.0.0.1',
      authToken: 'test-token',
    ).toTomlString();

    expect(config, contains('loginFailExit = false'));
  });

  test('FrpsConfig enables HTTP and HTTPS proxy listeners by default', () {
    final config = FrpsConfig().toTomlString();

    expect(config, contains('vhostHTTPPort = 8080'));
    expect(config, contains('vhostHTTPSPort = 8443'));
  });
}
