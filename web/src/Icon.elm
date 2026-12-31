module Icon exposing
    ( Icon
    , activity
    , archive
    , archiveRestore
    , arrowLeft
    , arrowRight
    , ban
    , bell
    , bot
    , brain
    , check
    , chevronDown
    , chevronRight
    , circle
    , circleAlert
    , circleCheck
    , circleDashed
    , circleDot
    , circlePause
    , circleQuestionMark
    , circleStop
    , circleX
    , clock
    , cloud
    , copy
    , cornerDownLeft
    , ellipsis
    , externalLink
    , eye
    , factory
    , fileText
    , folder
    , folderOpen
    , folderTree
    , gitBranch
    , gitMerge
    , gitPullRequest
    , gitPullRequestClosed
    , gitPullRequestDraft
    , hammer
    , history
    , house
    , inbox
    , keyRound
    , layers
    , lightbulb
    , link2
    , listChecks
    , listTodo
    , loaderCircle
    , lock
    , messageCircle
    , messageSquareText
    , monitor
    , moon
    , navigation
    , notebookPen
    , packageCheck
    , palette
    , pause
    , pencil
    , pin
    , play
    , plus
    , radio
    , refreshCw
    , rocket
    , scrollText
    , search
    , send
    , settings
    , shieldAlert
    , shieldCheck
    , sparkles
    , square
    , sun
    , terminal
    , trash2
    , triangleAlert
    , undo2
    , user
    , wandSparkles
    , wrench
    , x
    , zap
    )

{-| The Lucide icons (https://lucide.dev) the UI uses, from
chandru89new/elm-lucide, as values: a view picks one and Ui.icon draws it.
Add one here by its camelCased Lucide name.
-}

import Html exposing (Html)
import LucideIcons as L
import Svg


type alias Icon =
    List (Svg.Attribute Never) -> Html Never


activity : Icon
activity =
    L.activityIcon


archive : Icon
archive =
    L.archiveIcon


archiveRestore : Icon
archiveRestore =
    L.archiveRestoreIcon


arrowLeft : Icon
arrowLeft =
    L.arrowLeftIcon


arrowRight : Icon
arrowRight =
    L.arrowRightIcon


ban : Icon
ban =
    L.banIcon


bell : Icon
bell =
    L.bellIcon


bot : Icon
bot =
    L.botIcon


brain : Icon
brain =
    L.brainIcon


check : Icon
check =
    L.checkIcon


chevronDown : Icon
chevronDown =
    L.chevronDownIcon


chevronRight : Icon
chevronRight =
    L.chevronRightIcon


circle : Icon
circle =
    L.circleIcon


circleAlert : Icon
circleAlert =
    L.circleAlertIcon


circleCheck : Icon
circleCheck =
    L.circleCheckIcon


circleDashed : Icon
circleDashed =
    L.circleDashedIcon


circleDot : Icon
circleDot =
    L.circleDotIcon


circlePause : Icon
circlePause =
    L.circlePauseIcon


circleQuestionMark : Icon
circleQuestionMark =
    L.circleQuestionMarkIcon


circleStop : Icon
circleStop =
    L.circleStopIcon


circleX : Icon
circleX =
    L.circleXIcon


clock : Icon
clock =
    L.clockIcon


cloud : Icon
cloud =
    L.cloudIcon


copy : Icon
copy =
    L.copyIcon


cornerDownLeft : Icon
cornerDownLeft =
    L.cornerDownLeftIcon


ellipsis : Icon
ellipsis =
    L.ellipsisIcon


externalLink : Icon
externalLink =
    L.externalLinkIcon


eye : Icon
eye =
    L.eyeIcon


factory : Icon
factory =
    L.factoryIcon


fileText : Icon
fileText =
    L.fileTextIcon


folder : Icon
folder =
    L.folderIcon


folderOpen : Icon
folderOpen =
    L.folderOpenIcon


folderTree : Icon
folderTree =
    L.folderTreeIcon


gitBranch : Icon
gitBranch =
    L.gitBranchIcon


gitMerge : Icon
gitMerge =
    L.gitMergeIcon


gitPullRequest : Icon
gitPullRequest =
    L.gitPullRequestIcon


gitPullRequestClosed : Icon
gitPullRequestClosed =
    L.gitPullRequestClosedIcon


gitPullRequestDraft : Icon
gitPullRequestDraft =
    L.gitPullRequestDraftIcon


hammer : Icon
hammer =
    L.hammerIcon


history : Icon
history =
    L.historyIcon


house : Icon
house =
    L.houseIcon


inbox : Icon
inbox =
    L.inboxIcon


keyRound : Icon
keyRound =
    L.keyRoundIcon


layers : Icon
layers =
    L.layersIcon


lightbulb : Icon
lightbulb =
    L.lightbulbIcon


link2 : Icon
link2 =
    L.link2Icon


listChecks : Icon
listChecks =
    L.listChecksIcon


listTodo : Icon
listTodo =
    L.listTodoIcon


loaderCircle : Icon
loaderCircle =
    L.loaderCircleIcon


lock : Icon
lock =
    L.lockIcon


messageCircle : Icon
messageCircle =
    L.messageCircleIcon


messageSquareText : Icon
messageSquareText =
    L.messageSquareTextIcon


monitor : Icon
monitor =
    L.monitorIcon


moon : Icon
moon =
    L.moonIcon


navigation : Icon
navigation =
    L.navigationIcon


notebookPen : Icon
notebookPen =
    L.notebookPenIcon


packageCheck : Icon
packageCheck =
    L.packageCheckIcon


palette : Icon
palette =
    L.paletteIcon


pause : Icon
pause =
    L.pauseIcon


pencil : Icon
pencil =
    L.pencilIcon


pin : Icon
pin =
    L.pinIcon


play : Icon
play =
    L.playIcon


plus : Icon
plus =
    L.plusIcon


radio : Icon
radio =
    L.radioIcon


refreshCw : Icon
refreshCw =
    L.refreshCwIcon


rocket : Icon
rocket =
    L.rocketIcon


scrollText : Icon
scrollText =
    L.scrollTextIcon


search : Icon
search =
    L.searchIcon


send : Icon
send =
    L.sendIcon


settings : Icon
settings =
    L.settingsIcon


shieldAlert : Icon
shieldAlert =
    L.shieldAlertIcon


shieldCheck : Icon
shieldCheck =
    L.shieldCheckIcon


sparkles : Icon
sparkles =
    L.sparklesIcon


square : Icon
square =
    L.squareIcon


sun : Icon
sun =
    L.sunIcon


terminal : Icon
terminal =
    L.terminalIcon


trash2 : Icon
trash2 =
    L.trash2Icon


triangleAlert : Icon
triangleAlert =
    L.triangleAlertIcon


undo2 : Icon
undo2 =
    L.undo2Icon


user : Icon
user =
    L.userIcon


wandSparkles : Icon
wandSparkles =
    L.wandSparklesIcon


wrench : Icon
wrench =
    L.wrenchIcon


x : Icon
x =
    L.xIcon


zap : Icon
zap =
    L.zapIcon
