import 'package:flutter/services.dart';

class DeviceLockService {
  static const EventChannel _events = EventChannel('device_lock/events');

  static Stream<Map<String, dynamic>> get changes {
    return _events.receiveBroadcastStream().map((event) {
      if (event is! Map) {
        throw const FormatException('Device lock event was not a map');
      }
      return Map<String, dynamic>.from(event);
    });
  }
}
