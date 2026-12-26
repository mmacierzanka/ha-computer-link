#pragma once

#include "agentclient.h"
#include "messagearea.h"
#include "texts.h"

#include <QDeadlineTimer>
#include <QDialog>
#include <QPointer>

class PairingDialog;
class QCheckBox;
class QFormLayout;
class QLabel;
class QLineEdit;
class QPushButton;
class QScrollArea;
class QSpinBox;
class QTabWidget;
class SystemsTab;

class SettingsWindow : public QDialog
{
    Q_OBJECT

public:
    SettingsWindow(AgentClient *client, ServiceControl *service, QWidget *parent = nullptr);

    // Shows the window and brings it to the front.
    void present();
    // Presents the window unless the computer turns out to be paired. Waits for the service for a few seconds.
    void presentUnlessPaired();

protected:
    bool event(QEvent *event) override;
    bool eventFilter(QObject *watched, QEvent *event) override;
    void showEvent(QShowEvent *event) override;
    void hideEvent(QHideEvent *event) override;

private:
    enum Tab { General, Power, Systems, About };

    QScrollArea *createTab(const QList<QWidget *> &sections);
    QWidget *createServiceSection();
    QWidget *createHomeAssistantSection();
    QWidget *createNotificationsSection();
    QWidget *createScreenSection();
    QWidget *createShutdownSection();
    QWidget *createWakeOnLanSection();
    QWidget *createAboutSection();

    void decideLaunch();
    void updateState();
    void updateTimes();
    void updateScreenSection();
    void updateButtons();
    void focusNextStep();
    void growToFit();

    void showMessage(MessageArea::Kind kind, const QString &text);
    void showRequestError(const AgentClient::Reply &reply);
    void clearMessage();
    // Between these two an administrator's request is waiting for its answer.
    void startWaiting();
    void finishWaiting();

    void changeService();
    void cancelShutdown();
    void openPairing();
    void pair(const QString &url, const QString &code);
    void disconnectFromHomeAssistant();

    void loadSettings(); // then also the systems
    void loadSystems();
    // `keepEdits` leaves the fields that the user has changed.
    void fillFields(QJsonObject settings, bool keepEdits);
    // The difference between the fields and the settings of the daemon, as a PATCH body.
    QJsonObject changes() const;
    void applyChanges();

    AgentClient *const m_client;
    ServiceControl *const m_service;
    ServiceAction m_action = ServiceAction::None;
    QJsonObject m_settings;
    bool m_hasOtherSystems = false;
    bool m_wasConnected = false;
    QDeadlineTimer m_tabChoice; // until then the window may still choose the tab by itself
    bool m_loading = false; // the settings are being read
    QString m_connectionState; // of Home Assistant
    bool m_waiting = false;
    bool m_wasRestart = false;
    QPointer<QWidget> m_focusBefore;
    bool m_enableFocused = false;
    bool m_pairFocused = false;
    QTimer m_clock;
    QTimer m_launch; // runs until it is known whether to present the window

    QTabWidget *m_tabs;
    QList<QScrollArea *> m_scrolls; // one in each tab
    QLabel *m_serviceState;
    QPushButton *m_serviceButton;
    QFormLayout *m_homeAssistantForm;
    QLabel *m_connection;
    QLabel *m_connectionError;
    QLineEdit *m_address;
    MessageArea *m_unencrypted;
    QPushButton *m_pair;
    QPushButton *m_disconnect;
    QPointer<PairingDialog> m_pairing;
    QWidget *m_notifications;
    QCheckBox *m_allowNotifications;
    QWidget *m_screen;
    QCheckBox *m_allowUnlock;
    QLabel *m_unlockWarning;
    QFormLayout *m_shutdownForm;
    QLabel *m_pending;
    QPushButton *m_cancel;
    QSpinBox *m_shutdownDelay;
    QSpinBox *m_restartDelay;
    QSpinBox *m_restartIntoDelay;
    QFormLayout *m_wakeOnLanForm;
    QLabel *m_wakeOnLan;
    QLabel *m_interface;
    QLabel *m_mac;
    QPushButton *m_copyMac;
    SystemsTab *m_systems;
    QLabel *m_version;
    MessageArea *m_restartError;
    MessageArea *m_message;
    QPushButton *m_save;
    QPushButton *m_close;
};
