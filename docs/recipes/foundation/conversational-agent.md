# Conversational Agent

Often times robots are equipped with a speaker system and a microphone. We can use EMOS to trivially create a conversational interface on the robot. Our conversational agent will use a multimodal LLM for contextual question/answering utilizing the camera onboard the robot. Furthermore, it will use speech-to-text and text-to-speech models for converting audio to text and vice versa.

The conversation happens in real time. The robot prepares its answer while we are still speaking, so the answer starts right after we stop, and we can talk over the robot to stop it. In this recipe we will talk with the robot from the browser, through the web UI that EMOS creates for the recipe, which works even if the robot has no microphone or speaker of its own. At the end we will see what to change to use the ones onboard the robot. We will start by importing the relevant components that we want to string together.

```python
from agents.components import VLM, SpeechToText, TextToSpeech
```

[Components](../../intelligence/ai-components.md) are basic functional units in EMOS. Their inputs and outputs are defined using ROS [Topics](../../concepts/topics.md). And their function can be any input transformation, for example the inference of an ML model. Lets setup these components one by one. Since our input to the robot would be speech, we will setup the speech-to-text component first.

## SpeechToText Component

This component listens to an audio input topic (the Audio msg_type in EMOS) and publishes what was said to a text topic. It can also be configured to get the audio stream from microphones on board our robot. In our case the audio comes from the browser, so we will set `listen_on_device` to `False`. With `enable_vad` the component uses a small Voice Activity Detection (VAD) model, [Silero-VAD](https://github.com/snakers4/silero-vad), to pick out the speech in the audio stream and to tell when we have stopped speaking.

For the text we will use a topic of type `StreamingString` instead of a plain `String`. Along with the text, a `StreamingString` carries the turn of the conversation that the text belongs to. This is what lets the components that follow prepare an answer early, and drop an answer that we have interrupted.

```{note}
With **enable_vad** set to **True**, the component automatically downloads and deploys [Silero-VAD](https://github.com/snakers4/silero-vad) by default in ONNX format. This model has a small footprint and can be easily deployed on the edge. The pixi and container installs of EMOS already have what this model and the local speech-to-text model need. On a native install, add it with: `pip install onnxruntime sherpa-onnx`
```

```python
from agents.ros import Topic
from agents.config import SpeechToTextConfig

# Define input and output topics (pay attention to msg_type)
audio = Topic(name="audio0", msg_type="Audio")
speech = Topic(name="speech", msg_type="StreamingString")

listener = SpeechToText(
    inputs=[audio],  # the input topic we setup
    outputs=[speech],  # the output topic we setup
    config=SpeechToTextConfig(
        enable_local_model=True,  # use a speech-to-text model that runs on the robot
        enable_vad=True,  # option to listen for speech in the audio stream
        listen_on_device=False,  # hear the browser, leave it out to use the robot's microphone
        # The text so far is published at every pause of this length
        interim_transcripts=True,
        pause_duration_ms=96,
    ),
    trigger=audio,
    component_name="listener",
)
```

We did not give this component a model client. With `enable_local_model` it downloads a speech-to-text model and runs it on the robot itself. The last two options are already set by default and we have written them out to show them. At every short pause in our speech, the component publishes the text of what we have said so far, and the complete text follows when we are done. We will see what this is for in the next component.

```{seealso}
- Learn about the models that can run on the robot in [Local Models](local-models.md).
- Check the available defaults and options for the SpeechToTextConfig in the [API reference](../../apidocs/agents/agents.config). Among other things, the component can decide with a model whether we are done speaking, and recognize who is speaking.
```

The trigger parameter lets the component know that it has to perform its function (in this case model inference) when an input is received on this particular topic. In our configuration, the component will be triggered using voice activity detection on the continuous stream of audio being received from the browser. Next we will setup our VLM component.

## VLM Component

The VLM component takes as input a text topic (the output of the SpeechToText component) and an image topic, assuming we have a camera device onboard the robot publishing this topic. This component needs a model client with a VLM model. We will use the OllamaClient along with the *gemma4:latest* model, an opensource multimodal LLM available on Ollama. Furthermore, we will configure our VLM component using `VLMConfig`. We will set `stream=True` to make the VLM output text be published as a stream for downstream components that consume this output. In EMOS, streaming output can be chunked using a `break_character` in the config (Default: '.'). This way the downstream TextToSpeech component can start generating audio as soon as the first sentence is produced by the LLM.

This is also where the text published at every pause comes in. With `interim_generation`, the component starts on its answer as soon as that text arrives and holds it back until we are done speaking. If we said nothing more, the answer is ready and goes out at once.

We also set `chat_history=True`. By default a component does not remember the conversation. Every request it sends to the model contains only the system prompt and the current input. With `chat_history` on, the component also sends the conversation so far, so the user can ask a follow-up question. After "what is on the table?" they can ask "what colour is it?" and the model knows what "it" refers to.

The conversation is not kept forever. The component keeps the last ten turns, which can be changed with `history_size`. It also makes sure that the whole request fits in the model's context window. When the model runs on Ollama, the client knows the size of the window and the component works out its budget from it. Pictures are sent only with the turn they belong to. An earlier turn keeps a note saying that it had a picture, but the picture itself is not sent again. If the robot should be able to answer questions about something it saw a few turns ago, set `history_images` to the number of recent turns whose pictures should be sent along. Turns that are dropped from the conversation are forgotten. If you would rather keep a summary of them, set `history_compaction="summarize"`. The component then asks the model to summarize the dropped turns and keeps that summary at the start of the conversation.

To start a new conversation, say "chat reset". The phrase can be changed with `history_reset_phrase`. It is matched without case and without trailing punctuation, so the "Chat reset." that comes out of speech recognition works too. The system prompt stays in place. A recipe can also do this from an event or a routine by calling the component's `reset_history` action.

```{note}
Ollama is one of the most popular local LLM serving projects. Learn about setting up Ollama [here](https://ollama.com).
```

Here is the code for our VLM setup.

```python
from agents.clients import OllamaClient
from agents.models import OllamaModel
from agents.config import VLMConfig

# Define the image input topic and a new text output topic
camera = Topic(name="image_raw", msg_type="Image")
reply = Topic(name="reply", msg_type="StreamingString")

# Define a VLM component
assistant = VLM(
    inputs=[speech, camera],  # Notice the text input is the same as the output of the previous component
    outputs=[reply],
    # Define a model client (working with Ollama in this case)
    # OllamaModel is a generic wrapper for all ollama models
    model_client=OllamaClient(
        OllamaModel(name="assistant_model", checkpoint="gemma4:latest", think=False)
    ),
    config=VLMConfig(
        stream=True,
        chat_history=True,
        interim_generation=True,  # prepare the answer from the text at a pause (default)
    ),
    trigger=speech,
    component_name="assistant",  # We have also given our component an optional name
)
```

We can further customize our VLM component by giving it a system prompt. Its answers are going to be spoken aloud, so we ask for short and plain sentences.

```python
assistant.set_system_prompt(
    "You are a helpful robot talking with a person. The picture is what your "
    "camera sees right now. Your answers are spoken aloud, so reply in one or two "
    "short plain sentences, with no lists, symbols or emoji. If the person only "
    "tells you to stop, wait or be quiet, reply with just 'Okay.'"
)
```

Prompts can also be jinja2 templates, attached to the component or to a particular input topic. To learn more, check out [Prompt Engineering](prompt-engineering.md). After this we move on to setting up our last component.

## TextToSpeech Component

The TextToSpeech component setup will be very similar to the SpeechToText component. We will once again use a local model, this time a small Phonon model that runs on a single CPU core. The component can be configured to play audio on a playback device available onboard the robot. Since we are talking with the robot from the browser, we will instead send the audio to an output topic as a stream, by setting `stream_output` in our config, and the web UI will play it for us.

```{note}
The Phonon model needs the `ptts` Python package, which `emos install` does not add. The install command depends on your mode (Pixi: `cd ~/.local/share/emos && pixi add --pypi ptts`; Native: `pip install ptts`; Container: `docker exec -it emos pip install ptts`). Without `local_model_path`, the component uses its default local model, which needs no extra package (see [Local Models](local-models.md)).
```

```python
from agents.config import TextToSpeechConfig

# The robot's voice, as a stream for the browser
voice_out = Topic(name="voice_out", msg_type="Audio")

voice = TextToSpeech(
    inputs=[reply],
    outputs=[voice_out],
    config=TextToSpeechConfig(
        enable_local_model=True,
        device_local_model="cpu",
        local_model_path="gradium/phonon-31m-en",
        play_on_device=False,
        stream_output=True,
    ),
    trigger=reply,
    component_name="voice",
)
```

## Launching the Components

The final step in this example is to launch the components. This is done by passing the defined components to the launcher and calling the **bringup** method. EMOS also allows us to create a web-based UI for interacting with our conversational agent recipe.

Before that, we will add one event to our recipe. When we talk over the robot, the SpeechToText component lets the rest of the recipe know by publishing a voice signal, and we use it to stop the TextToSpeech component. Short words like "okay" or "mm-hmm" do not count as an interruption, so the robot keeps talking through them. To learn more about events, check out [Events & Actions](../../concepts/events-and-actions.md).

```python
from agents.ros import VOICE_SIGNALS_TOPIC, Action, Event, Launcher, VoiceSignal

# The speaker stops when the listener says that the person interrupts
signals = Topic(name=VOICE_SIGNALS_TOPIC, msg_type="VoiceSignal")
stop_speaking = Action(method=voice.stop_playback)

# Launch the components
launcher = Launcher()
launcher.add_pkg(
    components=[listener, assistant, voice],
    package_name="automatika_embodied_agents",
    multiprocessing=True,  # run each component in its own process
    events_actions={Event(signals.msg.kind == VoiceSignal.INTERRUPTED): stop_speaking},
)
launcher.enable_ui(inputs=[audio], outputs=[camera, voice_out, speech, reply])  # specify topics
launcher.bringup()
```

Et voila! We have setup a graph of three components that holds a conversation in real time. The complete example is as follows:

```{code-block} python
:caption: Multimodal Audio Conversational Agent
:linenos:
from agents.clients import OllamaClient
from agents.components import VLM, SpeechToText, TextToSpeech
from agents.config import SpeechToTextConfig, TextToSpeechConfig, VLMConfig
from agents.models import OllamaModel
from agents.ros import (
    VOICE_SIGNALS_TOPIC,
    Action,
    Event,
    Launcher,
    Topic,
    VoiceSignal,
)

audio = Topic(name="audio0", msg_type="Audio")
camera = Topic(name="image_raw", msg_type="Image")
# What the person said and what the agent answers, with the turn they belong to
speech = Topic(name="speech", msg_type="StreamingString")
reply = Topic(name="reply", msg_type="StreamingString")
# The agent's voice, as a stream for the browser
voice_out = Topic(name="voice_out", msg_type="Audio")

# Hears the microphone of the browser as a stream on its topic, a local model
# turns the speech into text
listener = SpeechToText(
    inputs=[audio],
    outputs=[speech],
    config=SpeechToTextConfig(
        enable_local_model=True,
        enable_vad=True,
        listen_on_device=False,
        # The text so far is published at every pause of this length
        interim_transcripts=True,
        pause_duration_ms=96,
    ),
    trigger=audio,
    component_name="listener",
)

# Answers about what the camera sees, sentence by sentence, and keeps the conversation
assistant = VLM(
    inputs=[speech, camera],
    outputs=[reply],
    model_client=OllamaClient(
        OllamaModel(name="assistant_model", checkpoint="gemma4:latest", think=False)
    ),
    config=VLMConfig(
        stream=True,
        chat_history=True,
        # The answer is prepared from the text at a pause, and spoken when the
        # turn ends with that text
        interim_generation=True,
    ),
    trigger=speech,
    component_name="assistant",
)
assistant.set_system_prompt(
    "You are a helpful robot talking with a person. The picture is what your "
    "camera sees right now. Your answers are spoken aloud, so reply in one or two "
    "short plain sentences, with no lists, symbols or emoji. If the person only "
    "tells you to stop, wait or be quiet, reply with just 'Okay.'"
)

# Speaks in the browser. The small Phonon model runs on one CPU core
voice = TextToSpeech(
    inputs=[reply],
    outputs=[voice_out],
    config=TextToSpeechConfig(
        enable_local_model=True,
        device_local_model="cpu",
        local_model_path="gradium/phonon-31m-en",
        play_on_device=False,
        stream_output=True,
    ),
    trigger=reply,
    component_name="voice",
)

# The speaker stops when the listener says that the person interrupts
signals = Topic(name=VOICE_SIGNALS_TOPIC, msg_type="VoiceSignal")
stop_speaking = Action(method=voice.stop_playback)

launcher = Launcher()
launcher.add_pkg(
    components=[listener, assistant, voice],
    package_name="automatika_embodied_agents",
    multiprocessing=True,
    events_actions={Event(signals.msg.kind == VoiceSignal.INTERRUPTED): stop_speaking},
)
# The page shows the camera, the talk with its texts, and takes the microphone
launcher.enable_ui(inputs=[audio], outputs=[camera, voice_out, speech, reply])
launcher.bringup()
```

## Web Based UI for Interacting with the Robot

To interact with topics on the robot, EMOS can create dynamically specified UIs. This is useful if the robot does not have a microphone/speaker interface or if one wants to communicate with it remotely. We will also like to see the images coming in from the robots camera to have more context of its answers.

In the code above, we already specified the input and output topics for the UI by calling the function `launcher.enable_ui`. The audio topic is its input, and the camera, the robot's voice and the two text topics are its outputs. Now we are ready to use our browser based UI.

````{note}
An EMOS install already has what the browser front end needs. Elsewhere, install [FastHTML](https://www.fastht.ml/) and [MonsterUI](https://github.com/AnswerDotAI/MonsterUI) with
```shell
pip install python-fasthtml monsterui
````

The client serves the web UI on **https://localhost:5001** if you have run it on your machine, or on **https://<IP_ADDRESS_OF_THE_ROBOT>:5001** if you have run it on the robot. The certificate is self-signed, so the browser asks you to accept it once.

On the page, press the **Talk** button of the audio input and let the browser use the microphone. The card now shows the conversation as it happens, with what we said and what the robot answered, next to the images from the camera.

```{figure} /_static/images/recipe_ui_conversation.gif
:alt: The web interface during a conversation: the camera image, the log, and the talk view moving with the voice of the speaker
:align: center

A conversation about what the camera sees, in the talk view of the audio input.
```

```{seealso}
[Web UI & API](../../concepts/web-ui.md) covers everything else the UI of a recipe can do.
```

## Using the Microphone and Speaker of the Robot

If the robot has a microphone and a speaker, the conversation can happen on the robot itself. For that we leave `listen_on_device` out of the SpeechToText config, so that the component listens on the microphone, and set `play_on_device` in the TextToSpeech config. An output topic is optional for the TextToSpeech component as it will be playing the audio directly on device.

```python
listener_config = SpeechToTextConfig(enable_local_model=True, enable_vad=True)

voice_config = TextToSpeechConfig(
    enable_local_model=True,
    device_local_model="cpu",
    local_model_path="gradium/phonon-31m-en",
    play_on_device=True,
)
```

However, merely utilizing speech can be problematic in robots, due to the hands free nature of the audio system. Therefore its useful to add wakeword detection, so that speech-to-text is only activated when the robot is called with a specific phrase (such as 'ok robot'). This is done by setting `enable_wakeword` to `True` in the SpeechToText config, along with `enable_vad`.

```{note}
With **enable_wakeword** set to **True**, the component downloads a small keyword-spotting model from [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) and listens for the phrase given in `wakeword_phrase`, which is 'ok robot' unless you set another one, or a list of them. Nothing is trained: any phrase works with the same model, and models for other languages are published with sherpa-onnx's keyword-spotting releases. The spotter needs the `sentencepiece` Python package, which is added in the same way as `ptts` above.
```

```{tip}
If the robot hears its own voice from the speaker and stops its answers, set `mute_while_agent_speaks` to `True` in the SpeechToText config.
```

---

```{tip}
**Promote this recipe to production.** While you are shaping it, run the script directly with `python recipe.py`. Once it is solid, drop it at `~/emos/recipes/<name>/recipe.py` and start it with `emos run <name>`, or from the dashboard. Either way every run is logged under `~/emos/logs`, and an operator gets a card to launch it from a browser. [Running Recipes](../../getting-started/running-recipes.md) covers the two ways of running a recipe and what differs per install mode.
```
