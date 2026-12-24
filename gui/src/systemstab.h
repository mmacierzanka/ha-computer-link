#pragma once

#include <QJsonObject>
#include <QWidget>

class QComboBox;
class QLabel;

// The other systems of this computer with the boot entry chosen for each of them, see GET /v1/systems in docs/api.md.
class SystemsTab : public QWidget
{
    Q_OBJECT

public:
    explicit SystemsTab(QWidget *parent = nullptr);

    // The answer to GET /v1/systems, and `home_assistant` of the status, which tells why there are no systems.
    void setSystems(const QJsonObject &answer, const QJsonObject &homeAssistant);
    // `boot_entries` of the settings. `keepEdits` leaves the choices that the user has changed.
    void setStored(const QJsonObject &bootEntries, bool keepEdits);
    // `boot_entries` to save, the same as the stored ones when nothing has changed.
    QJsonObject choices() const;
    void setEditable(bool editable);

Q_SIGNALS:
    void edited();

private:
    void createRows(const QJsonArray &systems);
    void updateLists(const QJsonObject &edits);
    // The changed choices by `agent_id`, an empty string for none.
    QJsonObject edits() const;

    QJsonObject m_answer;
    QJsonObject m_stored;
    QLabel *m_text;
    QWidget *m_rows = nullptr;
    QList<QComboBox *> m_lists; // in the order of the systems, none while the text tells why
};
