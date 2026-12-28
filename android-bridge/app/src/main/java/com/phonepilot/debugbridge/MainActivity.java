package com.phonepilot.debugbridge;

import android.Manifest;
import android.app.Activity;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.text.InputType;
import android.view.View;
import android.view.WindowInsets;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

public class MainActivity extends Activity {
    private static final int BLUETOOTH_PERMISSION = 1;
    private final Handler handler = new Handler(Looper.getMainLooper());
    private EditText address;
    private TextView status;
    private Button start;
    private Button stop;

    private final Runnable refresh = new Runnable() {
        @Override public void run() {
            boolean running = BridgeService.running;
            status.setText(BridgeService.status);
            address.setEnabled(!running);
            start.setEnabled(!running);
            stop.setEnabled(running);
            handler.postDelayed(this, 300);
        }
    };

    @Override public void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        int padding = Math.round(20 * getResources().getDisplayMetrics().density);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        content.setPadding(padding, padding, padding, padding);
        ScrollView page = new ScrollView(this);
        page.addView(content);
        page.setOnApplyWindowInsetsListener((view, insets) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                var bars = insets.getInsets(WindowInsets.Type.systemBars());
                view.setPadding(bars.left, bars.top, bars.right, bars.bottom);
            } else {
                view.setPadding(insets.getSystemWindowInsetLeft(), insets.getSystemWindowInsetTop(),
                        insets.getSystemWindowInsetRight(), insets.getSystemWindowInsetBottom());
            }
            return insets;
        });
        setContentView(page);

        TextView title = new TextView(this);
        title.setText("PhonePilot Bridge");
        title.setTextSize(24);
        content.addView(title);

        TextView label = new TextView(this);
        label.setText("IP компьютера в общей сети Wi-Fi");
        address = new EditText(this);
        address.setId(View.generateViewId());
        label.setLabelFor(address.getId());
        content.addView(label);
        address.setSingleLine(true);
        address.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        address.setHint("Например, 192.168.1.10");
        address.setText(getPreferences(MODE_PRIVATE).getString("pc_ip", ""));
        content.addView(address);

        start = new Button(this);
        start.setText("Подключить");
        start.setOnClickListener(view -> connect());
        content.addView(start);
        stop = new Button(this);
        stop.setText("Отключить");
        stop.setOnClickListener(view -> stopService(new Intent(this, BridgeService.class)));
        content.addView(stop);

        Button pairing = new Button(this);
        pairing.setText("Настройки Bluetooth");
        pairing.setOnClickListener(view -> startActivity(new Intent(Settings.ACTION_BLUETOOTH_SETTINGS)));
        content.addView(pairing);

        status = new TextView(this);
        status.setTextSize(16);
        content.addView(status);
    }

    private void connect() {
        String ip = address.getText().toString().trim();
        if (!ip.matches("(\\d{1,3}\\.){3}\\d{1,3}")) {
            address.setError("Введи IPv4-адрес компьютера");
            return;
        }
        for (String part : ip.split("\\.")) {
            if (Integer.parseInt(part) > 255) {
                address.setError("Проверь IPv4-адрес компьютера");
                return;
            }
        }
        if (Build.VERSION.SDK_INT >= 31 && checkSelfPermission(Manifest.permission.BLUETOOTH_CONNECT)
                != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.BLUETOOTH_CONNECT}, BLUETOOTH_PERMISSION);
            return;
        }
        getPreferences(MODE_PRIVATE).edit().putString("pc_ip", ip).apply();
        startForegroundService(new Intent(this, BridgeService.class).putExtra(BridgeService.SERVER_IP, ip));
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS)
                != PackageManager.PERMISSION_GRANTED && !getPreferences(MODE_PRIVATE).getBoolean("notifications_asked", false)) {
            getPreferences(MODE_PRIVATE).edit().putBoolean("notifications_asked", true).apply();
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 2);
        }
    }

    @Override public void onRequestPermissionsResult(int request, String[] permissions, int[] results) {
        super.onRequestPermissionsResult(request, permissions, results);
        if (request == BLUETOOTH_PERMISSION && results.length > 0) {
            if (results[0] == PackageManager.PERMISSION_GRANTED) connect();
            else BridgeService.status = "Разреши доступ к устройствам поблизости для подключения по Bluetooth.";
        }
    }

    @Override protected void onStart() {
        super.onStart();
        handler.post(refresh);
    }

    @Override protected void onStop() {
        handler.removeCallbacks(refresh);
        super.onStop();
    }
}
