#include "systemstab.h"

#include "messagearea.h"
#include "texts.h"

#include <QAbstractItemView>
#include <QComboBox>
#include <QGraphicsOpacityEffect>
#include <QGroupBox>
#include <QJsonArray>
#include <QLabel>
#include <QRegularExpression>
#include <QSignalBlocker>
#include <QVBoxLayout>
#include <QWheelEvent>

using namespace Qt::StringLiterals;

namespace
{
class EntryList : public QComboBox
{
public:
    EntryList()
    {
        // The names may be long, but the window stays as wide as it is.
        setSizeAdjustPolicy(QComboBox::AdjustToMinimumContentsLengthWithIcon);
        setMinimumContentsLength(20);
        setSizePolicy(QSizePolicy::Expanding, QSizePolicy::Fixed);
        view()->setTextElideMode(Qt::ElideMiddle);
        setFocusPolicy(Qt::StrongFocus); // not with the wheel
    }

protected:
    // The wheel scrolls the tab instead of changing whatever list is under the pointer.
    void wheelEvent(QWheelEvent *event) override { event->ignore(); }
};

struct Item {
    QString id;
    QString text;

    bool operator==(const Item &) const = default;
};

QList<Item> itemsOf(const QComboBox *list)
{
    QList<Item> items;
    for (int i = 0; i < list->count(); ++i)
        items << Item{list->itemData(i).toString(), list->itemText(i)};
    return items;
}
}

SystemsTab::SystemsTab(QWidget *parent)
    : QWidget(parent)
    , m_text(createValueLabel())
{
    auto *section = new QGroupBox(tr("Boot entries"));
    auto *content = new QVBoxLayout(section);
    content->addWidget(m_text);
    auto *layout = new QVBoxLayout(this);
    layout->setContentsMargins({});
    layout->addWidget(section);
}

void SystemsTab::setSystems(const QJsonObject &answer, const QJsonObject &status)
{
    const QJsonObject homeAssistant = status[u"home_assistant"].toObject();
    const QString hostname = status[u"hostname"].toString();
    const QJsonObject changed = edits();
    const QJsonArray systems = answer[u"systems"].toArray();
    const QJsonArray entries = answer[u"boot_entries"].toArray();
    QString reason;
    if (!answer[u"boot_entries"].isArray())
        reason = tr("The boot entries of this computer can't be read. They exist only if it starts with UEFI, not in "
                    "the BIOS mode (CSM, Legacy).");
    else if (!homeAssistant[u"url"].isString())
        reason = tr("First pair this computer with Home Assistant, on the General tab.");
    else if (!answer[u"systems"].isArray() && homeAssistant[u"state"].toString() != u"connected")
        reason = tr("The other systems aren't known until this computer connects to Home Assistant.");
    else if (!answer[u"systems"].isArray())
        reason = tr("The integration in Home Assistant is too old for this. Update HA Computer Link there.");
    else if (systems.isEmpty())
        reason = tr("Home Assistant doesn't know another system of this computer. Install HA Computer Link in the "
                    "other system. Then choose Reconfigure > Add another system for this computer in Home Assistant and "
                    "enter the code in that system.");

    const bool sameSystems = m_answer[u"systems"] == answer[u"systems"] && m_hostname == hostname && !m_lists.isEmpty()
                             && reason.isEmpty();
    m_answer = answer;
    m_hostname = hostname;
    if (!sameSystems)
        createRows(reason.isEmpty() ? systems : QJsonArray());
    if (reason.isEmpty()) {
        const bool suggests = std::any_of(systems.begin(), systems.end(), [](const QJsonValue &system) {
            return system[u"suggested_boot_entry"].isString();
        });
        reason = tr("When you press one of these buttons in Home Assistant, the computer starts from the entry chosen here. "
                    "Pick the same one as in the boot menu of the mainboard.");
        if (suggests)
            reason += u' ' + tr("The suggested one is what the system was last started from.");
        if (entries.isEmpty())
            reason = tr("The firmware of this computer has no boot entry that can be chosen.");
    }
    m_text->setText(reason);
    updateLists(changed);
}

void SystemsTab::setStored(const QJsonObject &bootEntries, bool keepEdits)
{
    const QJsonObject changed = keepEdits ? edits() : QJsonObject();
    m_stored = bootEntries;
    updateLists(changed);
}

QJsonObject SystemsTab::choices() const
{
    QJsonObject choices = m_stored;
    const QJsonObject changed = edits();
    for (auto edit = changed.begin(); edit != changed.end(); ++edit) {
        if (edit.value().toString().isEmpty())
            choices.remove(edit.key());
        else
            choices[edit.key()] = edit.value();
    }
    return choices;
}

void SystemsTab::setEditable(bool editable)
{
    if (m_rows)
        m_rows->setEnabled(editable);
}

bool SystemsTab::isNameless(const QJsonValue &system) const
{
    // Home Assistant adds a number to the second of two such names.
    static const QRegularExpression number(u" \\d+$"_s);
    const QString name = system[u"name"].toString();
    const auto isHostname = [this](const QString &text) { return text.compare(m_hostname, Qt::CaseInsensitive) == 0; };
    return !name.isEmpty() && (isHostname(name) || isHostname(QString(name).remove(number)));
}

void SystemsTab::createRows(const QJsonArray &systems)
{
    const bool enabled = m_rows && m_rows->isEnabled();
    m_lists.clear();
    delete m_rows;
    m_rows = nullptr;
    if (systems.isEmpty())
        return;
    m_rows = new QWidget;
    m_rows->setEnabled(enabled);
    auto *layout = new QVBoxLayout(m_rows);
    layout->setContentsMargins({});
    const auto nameless = std::count_if(systems.begin(), systems.end(),
                                        [this](const QJsonValue &system) { return isNameless(system); });
    int number = 0;
    for (const QJsonValue &system : systems) {
        // The name of its button in Home Assistant.
        QString text;
        if (!isNameless(system))
            text = tr("Restart into %1").arg(system[u"name"].toString());
        else if (nameless == 1)
            text = tr("Restart into another system");
        else
            text = tr("Restart into another system (%1)").arg(++number);
        // Not a buddy of the list, because “&” in the name would then become a shortcut.
        auto *label = createValueLabel();
        label->setText(Texts::breakable(text));
        QFont bold = label->font();
        bold.setBold(true);
        label->setFont(bold);
        auto *list = new EntryList;
        list->setAccessibleName(text);
        connect(list, &QComboBox::currentIndexChanged, this, &SystemsTab::edited);
        layout->addWidget(label);
        layout->addWidget(list);
        if (isNameless(system)) {
            auto *note = createValueLabel();
            note->setText(tr("The button and the name of this system appear after it connects to Home Assistant."));
            QFont small = note->font();
            small.setPointSizeF(small.pointSizeF() * 0.9);
            note->setFont(small);
            auto *dimmed = new QGraphicsOpacityEffect(note); // follows the theme, unlike a color
            dimmed->setOpacity(0.75);
            note->setGraphicsEffect(dimmed);
            list->setAccessibleDescription(note->text());
            layout->addWidget(note);
        }
        layout->addSpacing(6);
        m_lists << list;
    }
    m_text->parentWidget()->layout()->addWidget(m_rows);
    // Otherwise what is added later comes after the buttons of the window.
    QWidget *previous = m_text;
    for (QComboBox *list : std::as_const(m_lists)) {
        setTabOrder(previous, list);
        previous = list;
    }
}

void SystemsTab::updateLists(const QJsonObject &edits)
{
    const QJsonArray systems = m_answer[u"systems"].toArray();
    const QJsonArray entries = m_answer[u"boot_entries"].toArray();
    QHash<QString, int> names;
    for (const QJsonValue &entry : entries)
        ++names[entry[u"name"].toString()];
    for (qsizetype i = 0; i < m_lists.size(); ++i) {
        const QString agentId = systems[i][u"agent_id"].toString();
        const QString suggested = systems[i][u"suggested_boot_entry"].toString();
        const QString stored = std::as_const(m_stored)[agentId].toString();
        QList<Item> items{{{}, tr("Not chosen")}};
        for (const QJsonValue &entry : entries) {
            const QString id = entry[u"id"].toString();
            QString text = entry[u"name"].toString();
            if (names[text] > 1) // in front, where a long name can't push it out
                text = u"%1: %2"_s.arg(entry[u"number"].toString(), text);
            items << Item{id, id == suggested ? tr("%1 (suggested)").arg(text) : text};
        }
        const auto find = [&items](const QString &id) {
            return std::find_if(items.cbegin(), items.cend(), [&id](const Item &item) { return item.id == id; })
                - items.cbegin();
        };
        if (find(stored) == items.size())
            items.insert(1, {stored, tr("The chosen entry no longer exists")});
        const qsizetype edit = edits.contains(agentId) ? find(edits[agentId].toString()) : items.size();

        QComboBox *list = m_lists[i];
        const QSignalBlocker blocker(list);
        if (items != itemsOf(list)) { // else a list that is open stays so
            list->clear();
            for (const Item &item : std::as_const(items))
                list->addItem(item.text, item.id);
        }
        list->setCurrentIndex(int(edit < items.size() ? edit : find(stored)));
    }
    Q_EMIT edited();
}

QJsonObject SystemsTab::edits() const
{
    QJsonObject edits;
    const QJsonArray systems = m_answer[u"systems"].toArray();
    for (qsizetype i = 0; i < m_lists.size(); ++i) {
        const QString agentId = systems[i][u"agent_id"].toString();
        const QString chosen = m_lists[i]->currentData().toString();
        if (chosen != m_stored[agentId].toString())
            edits[agentId] = chosen;
    }
    return edits;
}
