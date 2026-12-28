package com.phonepilot.debugbridge;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.bluetooth.BluetoothAdapter;
import android.bluetooth.BluetoothDevice;
import android.bluetooth.BluetoothManager;
import android.bluetooth.BluetoothSocket;
import android.content.Intent;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.os.IBinder;

import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.Proxy;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.UUID;

public class BridgeService extends Service {
    static final String SERVER_IP = "server_ip";
    private static final String DEVICE_NAME = "PhonePilot-MotorDebug";
    private static final UUID SPP = UUID.fromString("00001101-0000-1000-8000-00805f9b34fb");
    private static final int LOG_LIMIT = 8192;
    static volatile boolean running;
    static volatile String status = "Мост отключён";

    private volatile boolean active;
    private volatile Network wifi;
    private BluetoothSocket socket;
    private Thread worker;
    private ConnectivityManager connectivity;
    private final ConnectivityManager.NetworkCallback wifiCallback = new ConnectivityManager.NetworkCallback() {
        @Override public void onAvailable(Network network) { wifi = network; }
        @Override public void onLost(Network network) {
            if (network.equals(wifi)) wifi = null;
        }
    };

    @Override public void onCreate() {
        super.onCreate();
        connectivity = getSystemService(ConnectivityManager.class);
        connectivity.registerNetworkCallback(new NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_WIFI).build(), wifiCallback);
    }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        if (worker != null) return START_NOT_STICKY;
        String ip = intent == null ? null : intent.getStringExtra(SERVER_IP);
        if (ip == null) {
            stopSelf();
            return START_NOT_STICKY;
        }
        NotificationChannel channel = new NotificationChannel("bridge", "Подключение робота",
                NotificationManager.IMPORTANCE_LOW);
        getSystemService(NotificationManager.class).createNotificationChannel(channel);
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class),
                PendingIntent.FLAG_IMMUTABLE);
        startForeground(1, new Notification.Builder(this, "bridge")
                .setSmallIcon(android.R.drawable.stat_sys_data_bluetooth)
                .setContentTitle("PhonePilot Bridge")
                .setContentText("Нажми, чтобы открыть статус и отключить мост")
                .setContentIntent(open)
                .setOngoing(true).build());
        active = true;
        running = true;
        status = "Подключение к плате…";
        worker = new Thread(() -> runBridge(ip), "phonepilot-bridge");
        worker.start();
        return START_NOT_STICKY;
    }

    private void runBridge(String ip) {
        while (active) {
            try {
                BluetoothManager manager = getSystemService(BluetoothManager.class);
                BluetoothAdapter adapter = manager.getAdapter();
                if (adapter == null || !adapter.isEnabled()) throw new IOException("Включи Bluetooth");
                BluetoothDevice board = null;
                for (BluetoothDevice device : adapter.getBondedDevices()) {
                    if (DEVICE_NAME.equals(device.getName())) {
                        board = device;
                        break;
                    }
                }
                if (board == null) throw new IOException("В настройках Bluetooth выполни сопряжение с " + DEVICE_NAME);

                URL server = new URL("http", ip, 8090, "/api/phone-bridge");
                try (BluetoothSocket connection = board.createRfcommSocketToServiceRecord(SPP)) {
                    synchronized (this) {
                        if (!active) return;
                        socket = connection;
                    }
                    status = "Bluetooth: подключение к " + DEVICE_NAME + "…";
                    connection.connect();
                    relay(connection, server);
                } finally {
                    synchronized (this) { socket = null; }
                }
            } catch (IOException | SecurityException error) {
                if (active) status = "Bluetooth: " + message(error) + "\nПовторное подключение…";
            }
            try {
                Thread.sleep(1000);
            } catch (InterruptedException stopped) {
                return;
            }
        }
    }

    private void relay(BluetoothSocket connection, URL server) throws IOException {
        var input = new BufferedInputStream(connection.getInputStream());
        var output = connection.getOutputStream();
        var logs = new ByteArrayOutputStream();
        var frame = new ByteArrayOutputStream(224);
        boolean overflow = false;
        if (active) status = "Bluetooth: плата подключена\nWi-Fi: ожидание данных ESP32…";
        while (active) {
            int next = input.read();
            if (next == -1) throw new IOException("Соединение с ESP32 закрыто");
            if (next != '\n') {
                if (frame.size() == 512) overflow = true;
                if (!overflow) frame.write(next);
                continue;
            }
            String line = overflow ? "" : frame.toString(StandardCharsets.UTF_8.name()).trim();
            overflow = false;
            frame.reset();
            if (line.startsWith("LOG ")) {
                byte[] log = (line.substring(4) + "\n").getBytes(StandardCharsets.UTF_8);
                if (logs.size() + log.length <= LOG_LIMIT) logs.write(log);
            } else if (line.startsWith("STATE ") || line.startsWith("STATE2 ") ||
                    line.startsWith("STATE3 ") || line.startsWith("STATE4 ")) {
                bridgeFrame(server, output, line, logs);
            }
        }
    }

    private void bridgeFrame(URL server, OutputStream output, String line, ByteArrayOutputStream logs) throws IOException {
        byte[] reply;
        try {
            Network network = wifi;
            if (network == null) throw new IOException("Подключи телефон к общей сети Wi-Fi");
            reply = exchange(network, server, line, logs);
        } catch (IOException error) {
            if (active) status = "Bluetooth: плата подключена\nПК по Wi-Fi: " + message(error);
            return;
        } finally {
            // ESP32 repeats its pending logs when it receives no signed reply.
            logs.reset();
        }
        if (!active) return;
        output.write(reply);
        output.flush();
        status = "Bluetooth: плата подключена\nWi-Fi: ПК на связи (" + server.getHost() + ":8090)";
    }

    private byte[] exchange(Network network, URL server, String line, ByteArrayOutputStream logs) throws IOException {
        HttpURLConnection request = (HttpURLConnection) network.openConnection(server, Proxy.NO_PROXY);
        try {
            request.setRequestMethod("POST");
            request.setDoOutput(true);
            request.setInstanceFollowRedirects(false);
            request.setConnectTimeout(200);
            request.setReadTimeout(250);
            request.setRequestProperty("Content-Type", "text/plain; charset=utf-8");
            byte[] state = (line + "\n").getBytes(StandardCharsets.UTF_8);
            request.setFixedLengthStreamingMode(state.length + logs.size());
            try (OutputStream body = request.getOutputStream()) {
                body.write(state);
                logs.writeTo(body);
            }
            int code = request.getResponseCode();
            if (code != 200) {
                if (code == 404) throw new IOException("Запусти обновлённый сервер через start.bat");
                if (code == 409) throw new IOException("ПК отклонил статус ESP32. Проверь сервер и ключ платы");
                throw new IOException("Сервер вернул HTTP " + code);
            }
            try (InputStream response = request.getInputStream()) {
                var reply = new ByteArrayOutputStream(112);
                for (int i = 0; i < 128; i++) {
                    int next = response.read();
                    if (next < 0) break;
                    reply.write(next);
                    if (next == '\n') return reply.toByteArray();
                }
                throw new IOException("Ответ сервера неполный");
            }
        } finally {
            request.disconnect();
        }
    }

    private static String message(Exception error) {
        String detail = error.getMessage();
        return detail == null ? error.getClass().getSimpleName() : detail;
    }

    @Override public synchronized void onDestroy() {
        active = false;
        running = false;
        status = "Мост отключён";
        if (worker != null) worker.interrupt();
        if (socket != null) {
            try { socket.close(); } catch (IOException ignored) { }
        }
        connectivity.unregisterNetworkCallback(wifiCallback);
        stopForeground(STOP_FOREGROUND_REMOVE);
        super.onDestroy();
    }

    @Override public IBinder onBind(Intent intent) { return null; }
}
